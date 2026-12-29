package llm

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strings"
)

// Streamer is implemented by providers that can stream a reply token by
// token. onDelta receives visible text as it arrives (reasoning blocks such as
// <think>…</think> are suppressed); the returned Response holds the full,
// cleaned reply, exactly as Complete would have returned it.
type Streamer interface {
	Stream(ctx context.Context, req Request, onDelta func(string)) (*Response, error)
}

// Stream runs req against p, streaming when the provider supports it and
// falling back to one Complete call (delivered as a single delta) otherwise.
func Stream(ctx context.Context, p Provider, req Request, onDelta func(string)) (*Response, error) {
	if s, ok := p.(Streamer); ok {
		return s.Stream(ctx, req, onDelta)
	}
	resp, err := p.Complete(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.Text != "" {
		onDelta(resp.Text)
	}
	return resp, nil
}

// streamClient has no overall timeout: a streamed reply may legitimately run
// for minutes, so the caller's context bounds it instead.
var streamClient = &http.Client{}

// thinkFilter hides <think>…</think> blocks from a token stream. Tags may be
// split across chunks, so a possible partial tag is held back until the next
// chunk decides it. Leading whitespace of the visible text is dropped, as
// stripThinking does for complete replies.
type thinkFilter struct {
	emit    func(string)
	pending string // undecided tail: maybe the start of a tag
	inThink bool
	started bool // emitted any visible, non-space text
	full    strings.Builder
}

const (
	thinkOpen  = "<think>"
	thinkClose = "</think>"
)

func newThinkFilter(emit func(string)) *thinkFilter { return &thinkFilter{emit: emit} }

func (f *thinkFilter) write(chunk string) {
	f.full.WriteString(chunk)
	s := f.pending + chunk
	f.pending = ""
	for s != "" {
		tag := thinkOpen
		if f.inThink {
			tag = thinkClose
		}
		if i := strings.Index(s, tag); i >= 0 {
			if !f.inThink {
				f.out(s[:i])
			}
			f.inThink = !f.inThink
			s = s[i+len(tag):]
			continue
		}
		// Hold back a suffix that could be the beginning of the tag.
		keep := partialSuffix(s, tag)
		if !f.inThink {
			f.out(s[:len(s)-keep])
		}
		f.pending = s[len(s)-keep:]
		return
	}
}

// flush emits whatever was held back once the stream has ended.
func (f *thinkFilter) flush() {
	if !f.inThink {
		f.out(f.pending)
	}
	f.pending = ""
}

func (f *thinkFilter) out(s string) {
	if !f.started {
		s = strings.TrimLeft(s, " \t\r\n")
		if s == "" {
			return
		}
		f.started = true
	}
	if s != "" {
		f.emit(s)
	}
}

// text is the complete reply with reasoning removed.
func (f *thinkFilter) text() string { return stripThinking(f.full.String()) }

// partialSuffix returns the length of the longest suffix of s that is a
// proper prefix of tag.
func partialSuffix(s, tag string) int {
	for n := min(len(tag)-1, len(s)); n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
}

// sseData calls fn with the payload of every "data:" line of a Server-Sent
// Events stream, until fn returns false or the stream ends.
func sseData(r io.Reader, fn func(data string) bool) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		if !fn(strings.TrimPrefix(data, " ")) {
			return nil
		}
	}
	return sc.Err()
}
