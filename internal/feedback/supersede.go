package feedback

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/Barben360/backsight/internal/fsutil"
)

// Supersession is what this PC's journal says about one memory (decision
// 0096 §5): By, the retire lines that invalidated it with a correction
// note (journal order), and Replaced, the memories the retire lines of
// its own document retired when it is that note. A restore appends an
// unhide and leaves both, so the link outlives it.
type Supersession struct {
	By       []Event
	Replaced []string
}

// Supersessions reads every month file of dir for the retire lines that
// name id, or whose note is doc (empty: none). The files are read line by
// line, and only lines holding id or doc are decoded: memory_read pays a
// scan, not a decode nor a copy, of the journal. A missing dir is
// nothing; a file that cannot be read stops the scan with what was found.
func Supersessions(dir, id, doc string) (Supersession, error) {
	var out Supersession
	files, err := MonthFiles(dir)
	if err != nil || id == "" {
		return out, err
	}
	for _, name := range files {
		if err := eachLine(filepath.Join(dir, name), func(line []byte) {
			hasID := bytes.Contains(line, []byte(id))
			if !hasID && (doc == "" || !bytes.Contains(line, []byte(doc))) {
				return
			}
			e, ok, _ := decodeLine(line)
			if !ok || e.Kind != KindRetire || e.Note == "" {
				return
			}
			for _, x := range e.IDs {
				if x == id {
					out.By = append(out.By, e)
				}
			}
			if doc != "" && e.Note == doc {
				for _, x := range e.IDs {
					if !slices.Contains(out.Replaced, x) {
						out.Replaced = append(out.Replaced, x)
					}
				}
			}
		}); err != nil {
			return out, err
		}
	}
	return out, nil
}

// eachLine calls fn with each line of file (its newline kept, a last line
// without one included), opened as the journal's readers open it, one
// line in memory at a time, whatever its length; a missing file has none.
func eachLine(file string, fn func([]byte)) error {
	f, err := fsutil.OpenShared(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			fn(line)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
