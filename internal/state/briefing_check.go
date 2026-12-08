package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/paths"
)

// BriefingCheck is jobs tick's last check of one briefing page's open
// items against GitHub (<state>/briefing-check/<page id>.json, decision
// 0096 §6): the page as it was checked (its last_refreshed_at, as the
// server wrote it), when, and the lines GitHub contradicts on every item
// they name. The SessionStart hook drops those lines from the page while
// the page is the one checked. Line keys, refs and counts only, never a
// line's text.
type BriefingCheck struct {
	Page        string    `json:"page"`
	RefreshedAt string    `json:"refreshed_at"`
	At          time.Time `json:"at"`
	// Lines: the page's open-item lines; Checked: of those, naming a pull
	// request, an issue or a release and checked; StillOpen: GitHub
	// agrees with one of the items a line names.
	Lines     int            `json:"lines"`
	Checked   int            `json:"checked"`
	StillOpen int            `json:"still_open"`
	Skipped   map[string]int `json:"skipped,omitempty"`
	// Contradicted: the lines every item of which GitHub says is done.
	Contradicted []BriefingCheckLine `json:"contradicted"`
}

// BriefingCheckLine is a contradicted line, by its key (BriefingLineKey),
// and what GitHub says of its items.
type BriefingCheckLine struct {
	Line  string       `json:"line"`
	Items []StatesItem `json:"items"`
}

// Dropped is whether the check contradicts the line whose key is key.
func (c BriefingCheck) Dropped(key string) bool {
	return slices.ContainsFunc(c.Contradicted, func(l BriefingCheckLine) bool { return l.Line == key })
}

// BriefingLineKey names a page's line without keeping its text: the first
// 16 hex digits of the SHA-256 of the line, spaces collapsed.
func BriefingLineKey(line string) string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(line), " ")))
	return hex.EncodeToString(sum[:8])
}

// BriefingCheckDir holds one record per briefing page.
func BriefingCheckDir(d paths.Dirs) string { return filepath.Join(d.State, "briefing-check") }

// pageFileName: a page id is a plain file name (the briefing pages' ids
// are a slug and a hash), or it gets no record.
var pageFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,199}$`)

var errPageID = errors.New("briefing page id is not a plain file name")

func briefingCheckFile(d paths.Dirs, page string) (string, error) {
	if !pageFileName.MatchString(page) {
		return "", errPageID
	}
	return filepath.Join(BriefingCheckDir(d), page+".json"), nil
}

// LoadBriefingCheck reads page's record; ok false when there is none, it
// does not parse, or it is another page's.
func LoadBriefingCheck(d paths.Dirs, page string) (BriefingCheck, bool) {
	path, err := briefingCheckFile(d, page)
	if err != nil {
		return BriefingCheck{}, false
	}
	var c BriefingCheck
	raw, err := fsutil.ReadFileShared(path)
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Page != page {
		return BriefingCheck{}, false
	}
	return c, true
}

// SaveBriefingCheck writes c atomically under its page's id.
func SaveBriefingCheck(d paths.Dirs, c BriefingCheck) error {
	path, err := briefingCheckFile(d, c.Page)
	if err != nil {
		return err
	}
	if c.Contradicted == nil {
		c.Contradicted = []BriefingCheckLine{}
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, append(raw, '\n'), 0o600)
}

// PruneBriefingChecks removes the records of the pages not in keep (pages
// the server no longer has).
func PruneBriefingChecks(d paths.Dirs, keep []string) {
	entries, err := os.ReadDir(BriefingCheckDir(d))
	if err != nil {
		return
	}
	for _, e := range entries {
		page, ok := strings.CutSuffix(e.Name(), ".json")
		if ok && pageFileName.MatchString(page) && !slices.Contains(keep, page) {
			_ = os.Remove(filepath.Join(BriefingCheckDir(d), e.Name()))
		}
	}
}
