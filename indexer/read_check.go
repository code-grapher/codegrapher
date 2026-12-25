package indexer

import (
	"errors"
	"slices"
	"strings"

	json "github.com/specscore/codegrapher/internal/jsoncompat"
	"github.com/specscore/codegrapher/lock"
	"github.com/specscore/codegrapher/store"
)

// ReadState says why an answer read from the index may be incomplete.
type ReadState string

// The reasons for a ReadWarning.
const (
	ReadUpdating    ReadState = "updating"    // an update is running
	ReadInterrupted ReadState = "interrupted" // an update failed or was killed
	ReadChanged     ReadState = "changed"     // an update ran during the read
	ReadFailed      ReadState = "unreadable"  // the index cannot be read
)

// repairCommand rebuilds an index that an interrupted update left behind.
const repairCommand = "codegrapher sync"

// ReadWarning tells the reader of an answer that it may be incomplete.
type ReadWarning struct {
	State   ReadState `json:"state"`
	Message string    `json:"message"`
	// Command repairs the index; empty if asking again is enough.
	Command string `json:"command,omitempty"`
}

func newReadWarning(state ReadState, err error) *ReadWarning {
	switch state {
	case ReadUpdating:
		return &ReadWarning{State: state, Command: repairCommand,
			Message: "The index is being updated, so this answer may be incomplete; ask again when the update has finished. If it never finishes, run `" + repairCommand + "` to repair the index"}
	case ReadInterrupted:
		return &ReadWarning{State: state, Command: repairCommand,
			Message: "An update of the index was interrupted, so this answer may be incomplete; run `" + repairCommand + "` to repair the index"}
	case ReadChanged:
		return &ReadWarning{State: state,
			Message: "The index was updated while this answer was being read, so it may be incomplete; ask again"}
	}
	return &ReadWarning{State: ReadFailed, Message: "The index could not be read, so this answer may be incomplete: " + store.AsCorrupt(err).Error()}
}

// AddTo adds the warning to a value that is about to be encoded as JSON: as the
// first field "indexWarning" of an object, and around anything else as
// {"indexWarning": ..., "results": value}. A nil warning returns value itself.
func (w *ReadWarning) AddTo(value any) (any, error) {
	if w == nil {
		return value, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	warning, err := json.Marshal(w)
	if err != nil {
		return nil, err
	}
	out := append([]byte(`{"indexWarning":`), warning...)
	switch {
	case string(data) == "{}":
	case data[0] == '{':
		return json.RawMessage(append(append(out, ','), data[1:]...)), nil
	default:
		out = append(append(out, `,"results":`...), data...)
	}
	return json.RawMessage(append(out, '}')), nil
}

// ReadCheck detects that the index was incomplete at any time during a read.
// Every reader must start one before it reads and ask for the Warning after.
type ReadCheck struct {
	stores []*store.Store
	lock   *lock.FileLock
	marks  []string
	atOpen *ReadWarning
}

// StartRead begins a read of stores, all of which belong to the project at root.
func StartRead(root string, stores []*store.Store) *ReadCheck {
	c := &ReadCheck{stores: stores, lock: projectLock(root)}
	c.marks, c.atOpen = c.look()
	return c
}

// StartRead begins a read of the whole index.
func (idx *Indexer) StartRead() *ReadCheck { return StartRead(idx.root, idx.Stores()) }

// Warning returns nil if the index has been complete and unchanged since the
// start of the read. It may be asked repeatedly.
func (c *ReadCheck) Warning() *ReadWarning {
	if c.atOpen != nil {
		return c.atOpen
	}
	marks, warning := c.look()
	if warning == nil && !slices.Equal(marks, c.marks) {
		warning = newReadWarning(ReadChanged, nil)
	}
	return warning
}

// look returns the marks of all stores and what they say about the index.
func (c *ReadCheck) look() ([]string, *ReadWarning) {
	// Without a lock, a marked index was abandoned, unless the update finished
	// after its marks were read. The second look tells.
	for range 2 {
		marks, incomplete, err := updateMarks(c.stores)
		switch {
		case errors.Is(err, store.ErrInterrupted):
			return nil, newReadWarning(ReadInterrupted, nil)
		case store.IsBusy(err):
			return nil, newReadWarning(ReadUpdating, nil)
		case err != nil:
			return nil, newReadWarning(ReadFailed, err)
		case !incomplete:
			return marks, nil
		case c.lock.HeldByLiveProcess():
			return nil, newReadWarning(ReadUpdating, nil)
		}
	}
	return nil, newReadWarning(ReadInterrupted, nil)
}

// updateMarks returns the stamp of every store's update mark, which each update
// changes, and whether any of them is set.
func updateMarks(stores []*store.Store) (marks []string, incomplete bool, err error) {
	for _, s := range stores {
		mark, err := s.MetadataStamp(updateIncompleteKey)
		if err != nil {
			return nil, false, err
		}
		marks = append(marks, mark)
		incomplete = incomplete || (mark != "" && !strings.HasPrefix(mark, "@"))
	}
	return marks, incomplete, nil
}
