//go:build windows

package supervise

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The server's per-user named objects (E34 ruling 1): Global\ names, so a
// supervisor started detached from SSH (session 0) and one started by the
// task (the console's session) see each other, carrying the user's SID so
// two users' projects never meet.

// userSID is this process's user, as an SDDL string.
func userSID() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

// objectName is backsight-<project>-<user SID>.
func objectName(project string) (string, error) {
	sid, err := userSID()
	if err != nil {
		return "", err
	}
	return "backsight-" + project + "-" + sid, nil
}

// userOnly is a security descriptor granting the user alone everything,
// inheriting nothing: D:P(A;;GA;;;<user SID>) (E34 W7).
func userOnly() (*windows.SecurityAttributes, string, error) {
	sid, err := userSID()
	if err != nil {
		return nil, "", err
	}
	sddl := "D:P(A;;GA;;;" + sid + ")"
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, "", err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, sddl, nil
}

var (
	kernel32           = windows.NewLazySystemDLL("kernel32.dll")
	procIsProcessInJob = kernel32.NewProc("IsProcessInJob")
	procOpenJobObject  = kernel32.NewProc("OpenJobObjectW")
	procSetInfoJob     = kernel32.NewProc("SetInformationJobObject")
)

// setKillOnClose makes job kill its processes when its last handle closes.
// It calls through LazyProc.Call, whose //go:uintptrescapes keeps info off
// the goroutine stack: x/sys's SetInformationJobObject takes a bare
// uintptr, so a stack move before the syscall could hand Windows a stale
// address and lose the limit.
func setKillOnClose(job windows.Handle) error {
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if r, _, e := procSetInfoJob.Call(uintptr(job), uintptr(windows.JobObjectExtendedLimitInformation), uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info)); r == 0 {
		return e
	}
	return nil
}

// jobObjectQuery is JOB_OBJECT_QUERY, which x/sys lacks.
const jobObjectQuery = 0x0004

// inJob is IsProcessInJob, which x/sys lacks (E34 W3's spike).
func inJob(process, job windows.Handle) (bool, error) {
	var in int32
	if r, _, e := procIsProcessInJob.Call(uintptr(process), uintptr(job), uintptr(unsafe.Pointer(&in))); r == 0 {
		return false, e
	}
	return in != 0, nil
}

// joinJob puts this process in the project's Job Object, kill-on-close,
// so every child it starts dies with it (E29 requirement 3); no child may
// break away (ruling: nothing it starts needs to, and one that left
// would outlive a killed supervisor). Its handle is never closed: the
// last handle's close kills the job's processes, this one included,
// which only its exit may do.
func joinJob(project string) error {
	name, err := objectName(project)
	if err != nil {
		return err
	}
	sa, _, err := userOnly()
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(`Global\` + name)
	if err != nil {
		return err
	}
	h, err := windows.CreateJobObject(sa, p)
	if err != nil {
		return fmt.Errorf("creating the job object Global\\%s: %w", name, err)
	}
	if err := setKillOnClose(h); err != nil {
		_ = windows.CloseHandle(h)
		return fmt.Errorf("setting the job object's limits: %w", err)
	}
	if in, err := inJob(windows.CurrentProcess(), h); err == nil && in {
		return nil // already in it (a test running a second Run of a project)
	}
	if err := windows.AssignProcessToJobObject(h, windows.CurrentProcess()); err != nil {
		_ = windows.CloseHandle(h)
		return fmt.Errorf("joining the job object: %w", err)
	}
	return nil
}

// InJob: pid is in the project's Job Object, the supervisor's or one of
// its children's (E34 W3: found by name from any of the user's sessions).
// No such job (no supervisor runs) is false, without an error.
func InJob(project string, pid int) (bool, error) {
	name, err := objectName(project)
	if err != nil {
		return false, err
	}
	return inNamedJob(name, pid)
}

// InNamedJob: pid is in NewNamedJob(project, suffix)'s Job Object; no such
// job is false, without an error.
func InNamedJob(project, suffix string, pid int) (bool, error) {
	name, err := objectName(project)
	if err != nil {
		return false, err
	}
	return inNamedJob(name+"-"+suffix, pid)
}

// inNamedJob: pid is in the Job Object Global\<name>, opened by name
// (never IsProcessInJob's "any job", which a CI runner's own job answers).
func inNamedJob(name string, pid int) (bool, error) {
	p, err := windows.UTF16PtrFromString(`Global\` + name)
	if err != nil {
		return false, err
	}
	r, _, e := procOpenJobObject.Call(jobObjectQuery, 0, uintptr(unsafe.Pointer(p)))
	if r == 0 {
		if errors.Is(e, windows.ERROR_FILE_NOT_FOUND) {
			return false, nil
		}
		return false, fmt.Errorf("opening the job object Global\\%s: %w", name, e)
	}
	job := windows.Handle(r)
	defer func() { _ = windows.CloseHandle(job) }()
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false, fmt.Errorf("opening process %d: %w", pid, err)
	}
	defer func() { _ = windows.CloseHandle(proc) }()
	return inJob(proc, job)
}

// interrupt sends CTRL_BREAK to the group p leads (childAttr gives every
// child its own); without a console it fails, and the caller kills.
func interrupt(p *os.Process) error {
	return windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(p.Pid))
}

// tree is a child's own unnamed kill-on-close Job Object, nested in the
// supervisor's: kill ends the child and what it started (the venv
// launcher's python, postgres' backends), and closing it once the child
// exited ends whatever it left. A zero job (the assignment failed) leaves
// the child alone to kill. kill and close may race (the loop kills while
// the child's Wait closes): a kill after the close does nothing.
type tree struct {
	mu     sync.Mutex
	job    windows.Handle
	closed bool
}

// ownTree puts the child, started suspended (childAttr), in a job of its
// own before resumeChild lets it run: nothing it starts can escape the
// job. On failure the child has no tree and the error says why.
func ownTree(p *os.Process) (*tree, error) {
	job, err := newJob(p.Pid)
	return &tree{job: job}, err
}

func newJob(pid int) (windows.Handle, error) {
	job, err := killOnCloseJob()
	if err != nil {
		return 0, fmt.Errorf("creating the child's job object: %w", err)
	}
	if err := assign(job, pid); err != nil {
		_ = windows.CloseHandle(job)
		return 0, fmt.Errorf("nesting the child's job object in the supervisor's: %w", err)
	}
	return job, nil
}

// killOnCloseJob is a new unnamed Job Object whose processes die when its
// last handle closes.
func killOnCloseJob() (windows.Handle, error) { return killOnCloseJobAs(nil, nil) }

// killOnCloseJobAs is killOnCloseJob with a security descriptor and a
// name.
func killOnCloseJobAs(sa *windows.SecurityAttributes, name *uint16) (windows.Handle, error) {
	job, err := windows.CreateJobObject(sa, name)
	if err != nil {
		return 0, err
	}
	if err := setKillOnClose(job); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// assign puts process pid in job.
func assign(job windows.Handle, pid int) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("opening process %d: %w", pid, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	return windows.AssignProcessToJobObject(job, h)
}

// Job is an unnamed kill-on-close Job Object for one-off processes (the
// native runtime's transient jobs: pg0's first start, VerifyDump's
// throwaway database): every process Start puts in it, and whatever
// those start, dies at Terminate or Close, or with this process.
type Job struct {
	mu sync.Mutex
	h  windows.Handle
}

// NewJob creates a Job.
func NewJob() (*Job, error) {
	h, err := killOnCloseJob()
	if err != nil {
		return nil, fmt.Errorf("creating a job object: %w", err)
	}
	return &Job{h: h}, nil
}

// NewNamedJob is a Job named Global\backsight-<project>-<user SID>-<suffix>,
// the user's alone (E34 W7): another backsight of the user finds its
// processes by that name (InNamedJob), as the guard's stray scan does
// VerifyDump's throwaway database's.
func NewNamedJob(project, suffix string) (*Job, error) {
	name, err := objectName(project)
	if err != nil {
		return nil, err
	}
	name += "-" + suffix
	sa, _, err := userOnly()
	if err != nil {
		return nil, err
	}
	p, err := windows.UTF16PtrFromString(`Global\` + name)
	if err != nil {
		return nil, err
	}
	h, err := killOnCloseJobAs(sa, p)
	if err != nil {
		return nil, fmt.Errorf("creating the job object Global\\%s: %w", name, err)
	}
	return &Job{h: h}, nil
}

// Start starts cmd in the job: suspended until it is in (nothing it
// starts escapes), without a window of its own, and with pg_ctl's
// restricted token when this process is an administrator's (postgres
// refuses to run as one, E34 ruling 4). A process that cannot be put in
// the job or resumed is killed, and Start fails.
func (j *Job) Start(cmd *exec.Cmd) error {
	attr := cmd.SysProcAttr
	if attr == nil {
		attr = &syscall.SysProcAttr{}
	}
	attr.CreationFlags |= windows.CREATE_SUSPENDED | noWindow()
	if isAdmin() {
		tok, err := restrictedToken()
		if err != nil {
			return fmt.Errorf("restricting the token for %s: %w", cmd.Path, err)
		}
		defer func() { _ = tok.Close() }()
		attr.Token = syscall.Token(tok)
	}
	cmd.SysProcAttr = attr
	if err := cmd.Start(); err != nil {
		return err
	}
	j.mu.Lock()
	h := j.h
	j.mu.Unlock()
	err := errors.New("the job is closed")
	if h != 0 {
		err = assign(h, cmd.Process.Pid)
	}
	if err == nil {
		err = resume(uint32(cmd.Process.Pid))
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("starting %s in its job object: %w", cmd.Path, err)
	}
	return nil
}

// Terminate kills every process of the job.
func (j *Job) Terminate() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.h == 0 {
		return nil
	}
	return windows.TerminateJobObject(j.h, 1)
}

// Close closes the job: whatever still runs in it dies.
func (j *Job) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.h == 0 {
		return nil
	}
	err := windows.CloseHandle(j.h)
	j.h = 0
	return err
}

// resumeChild lets the suspended child run; tests make it fail.
var resumeChild = func(p *os.Process) error { return resume(uint32(p.Pid)) }

// resume resumes the threads of the suspended process pid (Go's exec
// closes the main thread's handle).
func resume(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(snap) }()
	te := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	resumed := 0
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID != pid {
			continue
		}
		th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, te.ThreadID)
		if err != nil {
			return err
		}
		_, rerr := windows.ResumeThread(th)
		_ = windows.CloseHandle(th)
		if rerr != nil {
			return rerr
		}
		resumed++
	}
	if resumed == 0 {
		return fmt.Errorf("no thread of process %d found", pid)
	}
	return nil
}

// kill ends the child's job, else the child alone; after close, nothing
// (the child exited, its job is gone).
func (t *tree) kill(p *os.Process) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil
	}
	if t.job != 0 {
		return windows.TerminateJobObject(t.job, 1)
	}
	err := p.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

// close closes the job: what the child left running dies with it.
func (t *tree) close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.closed && t.job != 0 {
		_ = windows.CloseHandle(t.job)
	}
	t.closed = true
}
