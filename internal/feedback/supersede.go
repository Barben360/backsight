package feedback

import (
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
// name id, or whose note is doc (empty: none). Only lines holding id or
// doc are decoded: memory_read pays a scan, not a decode, of the journal.
// A missing dir is nothing; a file that cannot be read stops the scan
// with what was found.
func Supersessions(dir, id, doc string) (Supersession, error) {
	var out Supersession
	files, err := MonthFiles(dir)
	if err != nil || id == "" {
		return out, err
	}
	for _, name := range files {
		data, err := readShared(filepath.Join(dir, name))
		if err != nil {
			return out, err
		}
		for _, line := range bytes.Split(data, []byte{'\n'}) {
			hasID := bytes.Contains(line, []byte(id))
			if !hasID && (doc == "" || !bytes.Contains(line, []byte(doc))) {
				continue
			}
			e, ok, _ := decodeLine(line)
			if !ok || e.Kind != KindRetire || e.Note == "" {
				continue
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
		}
	}
	return out, nil
}

// readShared reads file whole, opened as the journal's readers open it;
// a missing file is empty.
func readShared(file string) ([]byte, error) {
	f, err := fsutil.OpenShared(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}
