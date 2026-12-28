package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeChain(t *testing.T, n int) (string, *Log) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if _, err := l.Append(Entry{Source: "test", Action: "Scale", Target: "deployments a/b"}); err != nil {
			t.Fatal(err)
		}
	}
	return path, l
}

func TestChainVerifiesAndResumes(t *testing.T) {
	path, l := writeChain(t, 3)
	if got := l.Recent(); len(got) != 3 || got[0].Seq != 3 {
		t.Fatalf("recent: %+v", got)
	}
	// Reopen: the chain continues from the last entry.
	l2, err := Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	e, err := l2.Append(Entry{Action: "Delete", Target: "pods a/c", Result: ResultDenied, Rule: "actions.deny"})
	if err != nil {
		t.Fatal(err)
	}
	if e.Seq != 4 || e.Prev == "" {
		t.Fatalf("resumed entry: %+v", e)
	}
	f, _ := os.Open(path)
	defer f.Close()
	res, err := Verify(f, nil)
	if err != nil || res.Entries != 4 {
		t.Fatalf("verify: %+v %v", res, err)
	}
}

func TestTamperingIsDetected(t *testing.T) {
	for name, mutate := range map[string]func([]string) []string{
		"edit":    func(l []string) []string { l[1] = strings.Replace(l[1], "Scale", "Apply", 1); return l },
		"delete":  func(l []string) []string { return append(l[:1], l[2:]...) },
		"reorder": func(l []string) []string { l[0], l[1] = l[1], l[0]; return l },
	} {
		path, _ := writeChain(t, 3)
		b, _ := os.ReadFile(path)
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		lines = mutate(lines)
		_, err := Verify(strings.NewReader(strings.Join(lines, "\n")), nil)
		var ce *ChainError
		if !errors.As(err, &ce) {
			t.Errorf("%s: tampering not detected (err=%v)", name, err)
			continue
		}
		if ce.Line < 1 || ce.Line > 2 {
			t.Errorf("%s: reported line %d", name, ce.Line)
		}
		// A broken file is refused on open.
		os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
		if _, err := Open(path, 10); err == nil {
			t.Errorf("%s: Open accepted a broken chain", name)
		}
	}
}

func TestExportFormats(t *testing.T) {
	_, l := writeChain(t, 2)
	entries := l.Recent()
	for _, f := range []string{FormatJSONL, FormatCloudEvents, FormatOTLP} {
		var buf bytes.Buffer
		if err := Write(&buf, f, entries); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if !json.Valid(bytes.SplitN(buf.Bytes(), []byte("\n"), 2)[0]) {
			t.Errorf("%s: first line is not JSON: %s", f, buf.String())
		}
	}
	ce := ToCloudEvent(entries[0])
	if ce.SpecVersion != "1.0" || ce.ID != entries[0].Hash || ce.Type != "dev.kubezilla.audit.scale.ok" {
		t.Errorf("cloudevent: %+v", ce)
	}
	if err := Write(io.Discard, "xml", entries); err == nil {
		t.Error("unknown format accepted")
	}
}

func TestSend(t *testing.T) {
	var got struct {
		ctype string
		body  []byte
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.ctype = r.Header.Get("Content-Type")
		got.body, _ = io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer t" {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()
	_, l := writeChain(t, 1)
	if err := Send(context.Background(), nil, srv.URL+"/v1/logs", FormatOTLP, map[string]string{"Authorization": "Bearer t"}, l.Recent()); err != nil {
		t.Fatal(err)
	}
	if got.ctype != "application/json" || !bytes.Contains(got.body, []byte(`"resourceLogs"`)) {
		t.Errorf("otlp request: %s %s", got.ctype, got.body)
	}
	if err := Send(context.Background(), nil, srv.URL, FormatCloudEvents, nil, l.Recent()); err == nil {
		t.Error("expected an error for a 401")
	}
}
