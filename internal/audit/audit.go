// Package audit keeps KubeZilla's tamper-evident audit trail: a JSON Lines
// file in which every entry carries the SHA-256 of the one before it, so
// editing, deleting or reordering any line breaks the chain and `kz audit
// verify` points at it. Entries export as CloudEvents or OpenTelemetry logs
// for a SIEM.
package audit

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Results.
const (
	ResultOK     = "ok"
	ResultFailed = "failed"
	ResultDenied = "denied"
)

// Entry is one audited action.
type Entry struct {
	Seq    int64     `json:"seq"`
	Time   time.Time `json:"time"`
	Source string    `json:"source"` // dashboard | cli | mcp
	// Actor is the human (or session) who asked for the action.
	Actor  string `json:"actor,omitempty"`
	Action string `json:"action"`
	Target string `json:"target"`
	Result string `json:"result"`
	Error  string `json:"error,omitempty"`
	// Rule is the policy rule that denied the action, if any.
	Rule string `json:"rule,omitempty"`
	// Plan, Strategy and Model describe an AI-proposed change.
	Plan     string `json:"plan,omitempty"`
	Strategy string `json:"strategy,omitempty"`
	Model    string `json:"model,omitempty"`
	// Identity and SPIFFE name the short-lived identity that applied it.
	Identity string `json:"identity,omitempty"`
	SPIFFE   string `json:"spiffe,omitempty"`
	// Prev is the hash of the previous entry ("" for the first); Hash is this
	// entry's hash, computed with Hash itself empty.
	Prev string `json:"prev"`
	Hash string `json:"hash"`
}

// ComputeHash returns the SHA-256 of the entry's canonical JSON with Hash
// cleared.
func ComputeHash(e Entry) string {
	e.Hash = ""
	b, _ := json.Marshal(e)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Log is an append-only, hash-chained audit log. With an empty path it keeps
// entries in memory only.
type Log struct {
	mu      sync.Mutex
	path    string
	recent  []Entry
	max     int
	lastSeq int64
	last    string
}

// DefaultPath is where the dashboard keeps its audit trail.
func DefaultPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "kubezilla", "audit.jsonl")
}

// Open opens (or creates) a log file and resumes its chain. It refuses a file
// whose chain is already broken, so tampering is never papered over.
func Open(path string, keep int) (*Log, error) {
	l := &Log{path: path, max: keep}
	if path == "" {
		return l, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	res, err := Verify(f, func(e Entry) { l.keep(e) })
	if err != nil {
		return nil, fmt.Errorf("audit log %s: %w (move it aside to start a new chain)", path, err)
	}
	l.lastSeq, l.last = res.LastSeq, res.LastHash
	return l, nil
}

// Path returns the file backing the log ("" when in memory).
func (l *Log) Path() string { return l.path }

func (l *Log) keep(e Entry) {
	l.recent = append(l.recent, e)
	if l.max > 0 && len(l.recent) > l.max {
		l.recent = l.recent[len(l.recent)-l.max:]
	}
}

// Append seals an entry into the chain and writes it. Time, Seq, Prev and
// Hash are filled in.
func (l *Log) Append(e Entry) (Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	e.Time = e.Time.UTC().Truncate(time.Microsecond)
	if e.Result == "" {
		e.Result = ResultOK
	}
	e.Seq = l.lastSeq + 1
	e.Prev = l.last
	e.Hash = ComputeHash(e)

	if l.path != "" {
		b, _ := json.Marshal(e)
		f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return e, err
		}
		_, werr := f.Write(append(b, '\n'))
		cerr := f.Close()
		if werr != nil {
			return e, werr
		}
		if cerr != nil {
			return e, cerr
		}
	}
	l.lastSeq, l.last = e.Seq, e.Hash
	l.keep(e)
	return e, nil
}

// Recent returns the newest entries first.
func (l *Log) Recent() []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Entry, len(l.recent))
	for i, e := range l.recent {
		out[len(l.recent)-1-i] = e
	}
	return out
}

// VerifyResult summarises a verified chain.
type VerifyResult struct {
	Entries  int
	LastSeq  int64
	LastHash string
}

// ChainError reports where a chain breaks.
type ChainError struct {
	Line   int
	Reason string
}

func (e *ChainError) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Reason) }

// Verify reads a JSONL audit trail and checks every hash and link. each, if
// set, sees every entry in order.
func Verify(r io.Reader, each func(Entry)) (VerifyResult, error) {
	var res VerifyResult
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	line := 0
	for sc.Scan() {
		line++
		raw := sc.Bytes()
		if len(raw) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(raw, &e); err != nil {
			return res, &ChainError{line, "not a JSON audit entry: " + err.Error()}
		}
		if e.Prev != res.LastHash {
			return res, &ChainError{line, "does not link to the previous entry (a line was removed, reordered or edited)"}
		}
		if e.Seq != res.LastSeq+1 {
			return res, &ChainError{line, fmt.Sprintf("sequence %d follows %d", e.Seq, res.LastSeq)}
		}
		if want := ComputeHash(e); e.Hash != want {
			return res, &ChainError{line, "hash mismatch: the entry was modified after it was written"}
		}
		res.Entries++
		res.LastSeq, res.LastHash = e.Seq, e.Hash
		if each != nil {
			each(e)
		}
	}
	return res, sc.Err()
}

// ReadAll returns every entry of a verified trail.
func ReadAll(r io.Reader) ([]Entry, error) {
	var out []Entry
	_, err := Verify(r, func(e Entry) { out = append(out, e) })
	return out, err
}
