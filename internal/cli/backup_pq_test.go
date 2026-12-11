package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	agelib "filippo.io/age"

	"github.com/Barben360/backsight/internal/backup"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/testtool"
)

// sidecarOf reads an archive's sidecar.
func sidecarOf(t *testing.T, archive string) backup.Manifest {
	t.Helper()
	list, err := backup.List(filepath.Dir(archive))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if e.Path == archive {
			return e.Manifest
		}
	}
	t.Fatalf("no sidecar for %s", archive)
	return backup.Manifest{}
}

// opens reports whether the archive decrypts with exactly these keys.
func opens(t *testing.T, archive string, ids ...agelib.Identity) bool {
	t.Helper()
	_, err := backup.Open(archive, ids, t.TempDir(), func(string) bool { return false })
	return err == nil
}

// A new install's first backup makes a post-quantum identity and encrypts
// to it.
func TestBackupNewIdentityIsPostQuantum(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	withBackupDocker(t)
	withClock(t, time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC))
	if code, out, errOut := run(t, "backup", "create"); code != output.OK {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	sec, _ := config.LoadSecrets(secretsFile(home))
	if !strings.HasPrefix(sec.BackupIdentity, "AGE-SECRET-KEY-PQ-1") || strings.Contains(sec.BackupIdentity, "\n") {
		t.Fatalf("identity %.22s…", sec.BackupIdentity)
	}
	id, err := agelib.ParseHybridIdentity(sec.BackupIdentity)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(pathsOf(home).Data, "backups", "backsight-20261210T040000Z.tar.gz.age")
	if m := sidecarOf(t, archive); len(m.Recipients) != 1 || m.Recipients[0] != id.Recipient().String() {
		t.Errorf("manifest recipients %.30q", m.Recipients)
	}
	if !opens(t, archive, id) {
		t.Error("the archive does not open with the post-quantum key")
	}
}

// An install whose key is X25519 keeps encrypting to it until the user
// rotates; rotate copies secrets.toml first, puts a post-quantum key first
// and keeps the old one, so the archives made before still verify; new
// archives are post-quantum only. A second rotate changes nothing.
func TestBackupIdentityRotate(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	withBackupDocker(t)
	old, _ := agelib.GenerateX25519Identity() //nolint:staticcheck // an install's key from before decision 0097
	if err := config.UpdateSecrets(secretsFile(home), func(s *config.Secrets) error { return s.Set("backup_identity", old.String()) }); err != nil {
		t.Fatal(err)
	}
	backups := filepath.Join(pathsOf(home).Data, "backups")

	// Before the rotation: still the old key, nothing changed on its own.
	withClock(t, time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC))
	if code, out, errOut := run(t, "backup", "create"); code != output.OK {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	classic := filepath.Join(backups, "backsight-20261209T040000Z.tar.gz.age")
	if m := sidecarOf(t, classic); len(m.Recipients) != 1 || m.Recipients[0] != old.Recipient().String() {
		t.Fatalf("before rotate: recipients %.30q", m.Recipients)
	}
	if sec, _ := config.LoadSecrets(secretsFile(home)); sec.BackupIdentity != old.String() {
		t.Fatal("the key changed without a rotate")
	}

	before, _ := os.ReadFile(secretsFile(home))
	withClock(t, time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC))
	code, out, errOut := run(t, "backup", "identity", "rotate")
	if code != output.OK || !strings.Contains(out, "identity show") || !strings.Contains(out, "post-quantum") {
		t.Fatalf("rotate: exit %d\n%s%s", code, out, errOut)
	}
	if strings.Contains(out+errOut, "AGE-SECRET-KEY") {
		t.Error("rotate printed a key")
	}
	// secrets.toml copied byte for byte first, private.
	cp := secretsFile(home) + ".bak-20261210T093000Z"
	if raw, err := os.ReadFile(cp); err != nil || string(raw) != string(before) {
		t.Errorf("copy: %v (same bytes: %v)", err, string(raw) == string(before))
	}
	if !strings.Contains(out, cp) {
		t.Errorf("the output does not name the copy %s:\n%s", cp, out)
	}
	sec, _ := config.LoadSecrets(secretsFile(home))
	lines := strings.Split(sec.BackupIdentity, "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "AGE-SECRET-KEY-PQ-1") || lines[1] != old.String() {
		t.Fatalf("backup_identity after rotate: %d line(s), first %.22s…", len(lines), lines[0])
	}
	pq, err := agelib.ParseHybridIdentity(lines[0])
	if err != nil {
		t.Fatal(err)
	}

	// The archive made before still verifies (and restores) with the
	// identities in secrets.toml.
	if code, out, _ := run(t, "backup", "verify", classic); code != output.OK || !strings.Contains(out, ": ok") {
		t.Errorf("verify the classic archive after rotate: exit %d\n%s", code, out)
	}
	// A new archive: post-quantum only, the old key cannot read it.
	withClock(t, time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))
	if code, out, errOut := run(t, "backup", "create"); code != output.OK {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	fresh := filepath.Join(backups, "backsight-20261210T100000Z.tar.gz.age")
	if m := sidecarOf(t, fresh); len(m.Recipients) != 1 || m.Recipients[0] != pq.Recipient().String() {
		t.Errorf("after rotate: recipients %.30q", m.Recipients)
	}
	if !opens(t, fresh, pq) || opens(t, fresh, old) {
		t.Error("the new archive is not post-quantum only")
	}
	if code, out, _ := run(t, "backup", "verify", fresh); code != output.OK {
		t.Errorf("verify the new archive: exit %d\n%s", code, out)
	}

	// Again: already post-quantum, nothing changed, no second copy.
	after, _ := os.ReadFile(secretsFile(home))
	withClock(t, time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC))
	if code, out, _ := run(t, "backup", "identity", "rotate"); code != output.OK || !strings.Contains(out, "already post-quantum") {
		t.Errorf("second rotate: exit %d\n%s", code, out)
	}
	if again, _ := os.ReadFile(secretsFile(home)); string(again) != string(after) {
		t.Error("the second rotate changed secrets.toml")
	}
	if _, err := os.Stat(secretsFile(home) + ".bak-20261210T110000Z"); err == nil {
		t.Error("the second rotate made a copy")
	}
}

// rotate refuses what it must not change: a key that is the user's own
// (backup.recipient), and an install with no key yet.
func TestBackupIdentityRotateRefusals(t *testing.T) {
	home := devInstall(t, true)
	if code, out, _ := run(t, "backup", "identity", "rotate"); code != output.OK || !strings.Contains(out, "no backup identity") {
		t.Errorf("no key yet: exit %d\n%s", code, out)
	}
	if sec, _ := config.LoadSecrets(secretsFile(home)); sec.BackupIdentity != "" {
		t.Error("rotate made a key where there was none")
	}
	old, _ := agelib.GenerateX25519Identity() //nolint:staticcheck // an install's key from before decision 0097
	_ = config.UpdateSecrets(secretsFile(home), func(s *config.Secrets) error { return s.Set("backup_identity", old.String()) })
	mine, _ := agelib.GenerateHybridIdentity()
	configure(t, home, "[backup]\nrecipient = \""+mine.Recipient().String()+"\"")
	before, _ := os.ReadFile(secretsFile(home))
	if code, _, errOut := run(t, "backup", "identity", "rotate"); code != output.NeedsUser || !strings.Contains(errOut, "backup.recipient") {
		t.Errorf("with backup.recipient: exit %d %q", code, errOut)
	}
	if after, _ := os.ReadFile(secretsFile(home)); string(after) != string(before) {
		t.Error("secrets.toml changed")
	}
	if ents, _ := filepath.Glob(secretsFile(home) + ".bak-*"); len(ents) != 0 {
		t.Errorf("copies made: %v", ents)
	}
}

// A post-quantum backup.recipient encrypts the archive, which the user's
// own key (--identity) verifies; a list mixing post-quantum and classic
// recipients is refused before anything is dumped.
func TestBackupConfiguredPostQuantumRecipient(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	dk := withBackupDocker(t)
	mine, _ := agelib.GenerateHybridIdentity()
	cfgPath := filepath.Join(home, "backsight", "config", "config.toml")
	base, _ := os.ReadFile(cfgPath)
	configure(t, home, "[backup]\nrecipient = \""+mine.Recipient().String()+"\"")
	withClock(t, time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC))
	if code, out, errOut := run(t, "backup", "create"); code != output.OK {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	archive := filepath.Join(pathsOf(home).Data, "backups", "backsight-20261210T040000Z.tar.gz.age")
	if m := sidecarOf(t, archive); len(m.Recipients) != 1 || m.Recipients[0] != mine.Recipient().String() {
		t.Errorf("recipients %.30q", m.Recipients)
	}
	if sec, _ := config.LoadSecrets(secretsFile(home)); sec.BackupIdentity != "" {
		t.Error("an identity was made beside the user's recipient")
	}
	key := filepath.Join(t.TempDir(), "key.txt")
	_ = os.WriteFile(key, []byte("# created: today\n"+mine.String()+"\n"), 0o600)
	if code, out, errOut := run(t, "backup", "verify", archive, "--identity", key); code != output.OK || !strings.Contains(out, ": ok") {
		t.Errorf("verify with the post-quantum --identity: exit %d\n%s%s", code, out, errOut)
	}

	classic, _ := agelib.GenerateX25519Identity() //nolint:staticcheck // a classic recipient a user configured
	_ = os.WriteFile(cfgPath, base, 0o600)
	configure(t, home, "[backup]\nrecipient = \""+mine.Recipient().String()+","+classic.Recipient().String()+"\"")
	dk.calls = nil
	withClock(t, time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC))
	code, _, errOut := run(t, "backup", "create")
	if code != output.Usage || !strings.Contains(errOut, "post-quantum") || !strings.Contains(errOut, "both") {
		t.Errorf("mixed recipients: exit %d %q", code, errOut)
	}
	for _, c := range dk.calls {
		if strings.Contains(c, "pg_dump") {
			t.Errorf("dumped before refusing: %q", c)
		}
	}
	if _, err := os.Stat(filepath.Join(pathsOf(home).Data, "backups", "backsight-20261210T050000Z.tar.gz.age")); err == nil {
		t.Error("an archive was written")
	}

	// A classic recipient alone keeps working.
	_ = os.WriteFile(cfgPath, base, 0o600)
	configure(t, home, "[backup]\nrecipient = \""+classic.Recipient().String()+"\"")
	withClock(t, time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC))
	if code, out, errOut := run(t, "backup", "create"); code != output.OK {
		t.Errorf("classic recipient: exit %d\n%s%s", code, out, errOut)
	}
}

// show prints every key, the current one first; import takes that output
// back, post-quantum and classic keys in their order.
func TestBackupIdentityShowImportSeveralKeys(t *testing.T) {
	home := devInstall(t, true)
	oldOut, oldIn, oldErr := stdoutIsTerminal, stdinIsTerminal, stderrIsTerminal
	t.Cleanup(func() { stdoutIsTerminal, stdinIsTerminal, stderrIsTerminal = oldOut, oldIn, oldErr })
	stdoutIsTerminal, stdinIsTerminal, stderrIsTerminal = func() bool { return false }, func() bool { return false }, func() bool { return true }

	pq, _ := agelib.GenerateHybridIdentity()
	old, _ := agelib.GenerateX25519Identity() //nolint:staticcheck // an install's key from before decision 0097
	f := filepath.Join(t.TempDir(), "keys.txt")
	_ = os.WriteFile(f, []byte("# current\n"+pq.String()+"\n\n# older backups\n"+old.String()+"\n"), 0o600)
	if code, _, errOut := run(t, "backup", "identity", "import", f); code != output.OK {
		t.Fatalf("import: exit %d %s", code, errOut)
	}
	if sec, _ := config.LoadSecrets(secretsFile(home)); sec.BackupIdentity != pq.String()+"\n"+old.String() {
		t.Fatalf("stored %d line(s)", strings.Count(sec.BackupIdentity, "\n")+1)
	}
	code, out, errOut := run(t, "backup", "identity", "show")
	if code != output.OK || out != pq.String()+"\n"+old.String()+"\n" || !strings.Contains(errOut, "first") {
		t.Errorf("show: exit %d, %d line(s)\nstderr %q", code, strings.Count(out, "\n"), errOut)
	}
	// One bad line refuses the whole input, quoting no key.
	_ = os.WriteFile(f, []byte(pq.String()+"\nAGE-SECRET-KEY-1NOTAKEY\n"), 0o600)
	if code, _, errOut := run(t, "backup", "identity", "import", "--force", f); code != output.Usage || strings.Contains(errOut, "AGE-SECRET-KEY-1NOTAKEY") {
		t.Errorf("a bad key: exit %d %q", code, errOut)
	}
}

// After a rotation, restore still reads an archive made with the classic
// key, from the identities in secrets.toml alone.
func TestRestoreReadsAClassicArchiveAfterRotate(t *testing.T) {
	home := devInstall(t, true)
	port := fakeHindsight(t)
	pointAt(t, home, port)
	dk := &restoreDocker{lock: pathsOf(home).MaintenanceLock(), rows: 10, copies: map[string]int{}, running: true}
	old, oldPoll := composeRunner, healthPoll
	composeRunner, healthPoll = dk, time.Millisecond
	t.Cleanup(func() { composeRunner, healthPoll = old, oldPoll })
	classic, _ := agelib.GenerateX25519Identity() //nolint:staticcheck // an install's key from before decision 0097
	_ = config.UpdateSecrets(secretsFile(home), func(s *config.Secrets) error { return s.Set("backup_identity", classic.String()) })
	withClock(t, time.Date(2026, 10, 25, 4, 0, 0, 0, time.UTC))
	if code, out, errOut := run(t, "backup", "create"); code != output.OK {
		t.Fatalf("backup: exit %d\n%s%s", code, out, errOut)
	}
	archive := filepath.Join(pathsOf(home).Data, "backups", "backsight-20261025T040000Z.tar.gz.age")
	if m := sidecarOf(t, archive); m.Recipients[0] != classic.Recipient().String() {
		t.Fatal("the archive is not the classic key's")
	}
	withClock(t, time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
	if code, out, errOut := run(t, "backup", "identity", "rotate"); code != output.OK {
		t.Fatalf("rotate: exit %d\n%s%s", code, out, errOut)
	}
	if code, out, errOut := run(t, "bank", "apply"); code != output.OK {
		t.Fatalf("bank apply: exit %d\n%s%s", code, out, errOut)
	}
	dk.rows, dk.calls, dk.unlocked = 25, nil, nil
	if code, out, errOut := run(t, "restore", archive); code != output.OK {
		t.Fatalf("restore: exit %d\n%s%s", code, out, errOut)
	}
	if dk.rows != 10 {
		t.Errorf("the database holds %d rows, want the archive's 10", dk.rows)
	}
	// The safety archive restore made first is the new key's.
	var safety string
	for _, b := range backupsIn(home) {
		if strings.HasSuffix(b, ".age") && !strings.Contains(b, "20261025T040000Z") {
			safety = filepath.Join(pathsOf(home).Data, "backups", b)
		}
	}
	if safety == "" || !backup.PostQuantum(sidecarOf(t, safety).Recipients[0]) {
		t.Errorf("safety archive %q is not post-quantum", safety)
	}
}

// A key change between the start of a backup and its lock (here a rotate
// while the bank config is read) must not give an archive encrypted to the
// old key that holds the new key's secrets.toml: the archive's recipients
// are the first key of the secrets.toml it holds.
func TestBackupRecipientsMatchTheArchivedSecrets(t *testing.T) {
	home := devInstall(t, true)
	old, _ := agelib.GenerateX25519Identity() //nolint:staticcheck // an install's key from before decision 0097
	_ = config.UpdateSecrets(secretsFile(home), func(s *config.Secrets) error { return s.Set("backup_identity", old.String()) })
	rotated := false
	pointAt(t, home, proxyHindsight(t, fakeHindsight(t), func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/config") && !rotated {
			rotated = true
			if _, err := rotateBackupIdentity(pathsOf(home), time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)); err != nil {
				t.Error(err)
			}
		}
		return false
	}))
	withBackupDocker(t)
	withClock(t, time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC))
	if code, out, errOut := run(t, "backup", "create"); code != output.OK {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	if !rotated {
		t.Fatal("the bank config was not read: the race is not exercised")
	}
	sec, _ := config.LoadSecrets(secretsFile(home))
	ids, err := backup.Identities(sec.BackupIdentity)
	if err != nil || len(ids) != 2 {
		t.Fatalf("after rotate: %d key(s), %v", len(ids), err)
	}
	archive := filepath.Join(pathsOf(home).Data, "backups", "backsight-20261210T040000Z.tar.gz.age")
	out := t.TempDir()
	if _, err := backup.Open(archive, ids, out, func(n string) bool { return n == "secrets.toml" }); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(out, "secrets.toml"))
	_ = os.WriteFile(filepath.Join(out, "s.toml"), raw, 0o600)
	archived, err := config.LoadSecrets(filepath.Join(out, "s.toml"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := backup.Identities(archived.BackupIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if m := sidecarOf(t, archive); len(m.Recipients) != 1 || m.Recipients[0] != backup.RecipientOf(first[0]) {
		t.Errorf("archive recipients %.30q, the archived secrets.toml's first key is for %.30q", m.Recipients, backup.RecipientOf(first[0]))
	}
	if !opens(t, archive, first[0]) {
		t.Error("the archived secrets.toml's first key does not open the archive")
	}
}

// rotate changes the key only under the maintenance lock, and only on the
// server's host: a held lock or a client of a shared server leaves
// secrets.toml as it is.
func TestBackupIdentityRotateNeedsTheLockAndTheHost(t *testing.T) {
	home := devInstall(t, true)
	old, _ := agelib.GenerateX25519Identity() //nolint:staticcheck // an install's key from before decision 0097
	_ = config.UpdateSecrets(secretsFile(home), func(s *config.Secrets) error { return s.Set("backup_identity", old.String()) })
	before, _ := os.ReadFile(secretsFile(home))
	unchanged := func(what string) {
		t.Helper()
		if after, _ := os.ReadFile(secretsFile(home)); string(after) != string(before) {
			t.Errorf("%s: secrets.toml changed", what)
		}
		if ents, _ := filepath.Glob(secretsFile(home) + ".bak-*"); len(ents) != 0 {
			t.Errorf("%s: copies made: %v", what, ents)
		}
	}
	lock := pathsOf(home).MaintenanceLock()
	_ = os.MkdirAll(filepath.Dir(lock), 0o700)
	_ = os.WriteFile(lock, []byte(`{"pid":`+strconv.Itoa(testtool.OtherPID())+`,"command":"backup create"}`), 0o600)
	if code, _, errOut := run(t, "backup", "identity", "rotate"); code != output.Blocked || !strings.Contains(errOut, "maintenance in progress") {
		t.Errorf("lock held: exit %d %q", code, errOut)
	}
	unchanged("lock held")
	_ = os.Remove(lock)

	cfgPath := filepath.Join(home, "backsight", "config", "config.toml")
	raw, _ := os.ReadFile(cfgPath)
	_ = os.WriteFile(cfgPath, []byte(strings.Replace(string(raw), "[server]\n", "[server]\nmode = \"remote\"\n", 1)), 0o600)
	if code, _, errOut := run(t, "backup", "identity", "rotate"); code != output.Usage || !strings.Contains(errOut, "client of the server") {
		t.Errorf("client of a shared server: exit %d %q", code, errOut)
	}
	unchanged("client")
}

// import reads keys separated by any space, on one line or several, and
// names a bad key by its line in the input, never quoting it.
func TestBackupIdentityImportReadsTheInputAsWritten(t *testing.T) {
	home := devInstall(t, true)
	pq, _ := agelib.GenerateHybridIdentity()
	old, _ := agelib.GenerateX25519Identity() //nolint:staticcheck // an install's key from before decision 0097
	f := filepath.Join(t.TempDir(), "keys.txt")
	retired, _ := agelib.GenerateHybridIdentity()
	// A key commented out is not imported.
	_ = os.WriteFile(f, []byte("# my keys\n"+pq.String()+" \t"+old.String()+"\n  # "+retired.String()+"\n"), 0o600)
	if code, _, errOut := run(t, "backup", "identity", "import", f); code != output.OK {
		t.Fatalf("one line: exit %d %s", code, errOut)
	}
	if sec, _ := config.LoadSecrets(secretsFile(home)); sec.BackupIdentity != pq.String()+"\n"+old.String() {
		t.Errorf("stored %d line(s)", strings.Count(sec.BackupIdentity, "\n")+1)
	}
	const bad = "AGE-SECRET-KEY-1NOTAKEYATALL"
	_ = os.WriteFile(f, []byte("# created: today\n# public key: age1xyz\n\n"+pq.String()+"\n"+bad+"\n"), 0o600)
	code, _, errOut := run(t, "backup", "identity", "import", "--force", f)
	if code != output.Usage || !strings.Contains(errOut, "line 5") || strings.Contains(errOut, bad) || strings.Contains(errOut, "line 2") {
		t.Errorf("a bad key on line 5: exit %d %q", code, errOut)
	}
}
