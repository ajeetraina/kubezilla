package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ajeetraina/kubezilla/internal/version"
)

// Export formats.
const (
	FormatJSONL       = "jsonl"
	FormatCloudEvents = "cloudevents"
	FormatOTLP        = "otlp"
)

// CloudEvent is a CloudEvents 1.0 event in structured JSON mode.
type CloudEvent struct {
	SpecVersion     string `json:"specversion"`
	ID              string `json:"id"`
	Source          string `json:"source"`
	Type            string `json:"type"`
	Subject         string `json:"subject,omitempty"`
	Time            string `json:"time"`
	DataContentType string `json:"datacontenttype"`
	Data            Entry  `json:"data"`
}

// ToCloudEvent maps an entry to a CloudEvent. The ID is the entry hash, so
// a SIEM can deduplicate re-exports.
func ToCloudEvent(e Entry) CloudEvent {
	return CloudEvent{
		SpecVersion:     "1.0",
		ID:              e.Hash,
		Source:          "kubezilla/" + firstNonEmpty(e.Source, "kz"),
		Type:            "dev.kubezilla.audit." + strings.ToLower(eventType(e)),
		Subject:         e.Target,
		Time:            e.Time.UTC().Format(time.RFC3339Nano),
		DataContentType: "application/json",
		Data:            e,
	}
}

func eventType(e Entry) string {
	t := e.Action
	if i := strings.IndexAny(t, ":→ "); i > 0 {
		t = t[:i]
	}
	if t == "" {
		t = "action"
	}
	return t + "." + e.Result
}

// OTLP JSON (OpenTelemetry logs data model, /v1/logs).
type otlpLogs struct {
	ResourceLogs []otlpResourceLogs `json:"resourceLogs"`
}
type otlpResourceLogs struct {
	Resource  otlpResource    `json:"resource"`
	ScopeLogs []otlpScopeLogs `json:"scopeLogs"`
}
type otlpResource struct {
	Attributes []otlpKV `json:"attributes"`
}
type otlpScopeLogs struct {
	Scope      otlpScope    `json:"scope"`
	LogRecords []otlpRecord `json:"logRecords"`
}
type otlpScope struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}
type otlpRecord struct {
	TimeUnixNano   string   `json:"timeUnixNano"`
	SeverityNumber int      `json:"severityNumber"`
	SeverityText   string   `json:"severityText"`
	Body           otlpAny  `json:"body"`
	Attributes     []otlpKV `json:"attributes"`
}
type otlpKV struct {
	Key   string  `json:"key"`
	Value otlpAny `json:"value"`
}
type otlpAny struct {
	StringValue *string `json:"stringValue,omitempty"`
	IntValue    *string `json:"intValue,omitempty"`
}

func str(s string) otlpAny  { return otlpAny{StringValue: &s} }
func num(n int64) otlpAny   { v := strconv.FormatInt(n, 10); return otlpAny{IntValue: &v} }
func kv(k, v string) otlpKV { return otlpKV{Key: k, Value: str(v)} }

// ToOTLP renders entries as an OTLP/JSON logs request body.
func ToOTLP(entries []Entry) ([]byte, error) {
	recs := make([]otlpRecord, 0, len(entries))
	for _, e := range entries {
		sev, text := 9, "INFO"
		switch e.Result {
		case ResultFailed:
			sev, text = 17, "ERROR"
		case ResultDenied:
			sev, text = 13, "WARN"
		}
		attrs := []otlpKV{
			kv("kubezilla.action", e.Action), kv("kubezilla.target", e.Target), kv("kubezilla.result", e.Result),
			{Key: "kubezilla.seq", Value: num(e.Seq)}, kv("kubezilla.hash", e.Hash), kv("kubezilla.prev", e.Prev),
		}
		for k, v := range map[string]string{
			"kubezilla.source": e.Source, "enduser.id": e.Actor, "kubezilla.error": e.Error, "kubezilla.policy.rule": e.Rule,
			"kubezilla.plan": e.Plan, "kubezilla.strategy": e.Strategy, "gen_ai.request.model": e.Model,
			"kubezilla.identity": e.Identity, "kubezilla.spiffe_id": e.SPIFFE,
		} {
			if v != "" {
				attrs = append(attrs, kv(k, v))
			}
		}
		body := fmt.Sprintf("%s %s: %s", e.Action, e.Target, e.Result)
		recs = append(recs, otlpRecord{
			TimeUnixNano: strconv.FormatInt(e.Time.UnixNano(), 10), SeverityNumber: sev, SeverityText: text,
			Body: str(body), Attributes: sortKV(attrs),
		})
	}
	doc := otlpLogs{ResourceLogs: []otlpResourceLogs{{
		Resource:  otlpResource{Attributes: []otlpKV{kv("service.name", "kubezilla"), kv("service.version", version.Version)}},
		ScopeLogs: []otlpScopeLogs{{Scope: otlpScope{Name: "kubezilla.audit", Version: "1"}, LogRecords: recs}},
	}}}
	return json.Marshal(doc)
}

func sortKV(a []otlpKV) []otlpKV {
	// Keep the fixed attributes first and the optional ones in key order so
	// output is deterministic.
	fixed, opt := a[:6], append([]otlpKV(nil), a[6:]...)
	for i := 1; i < len(opt); i++ {
		for j := i; j > 0 && opt[j].Key < opt[j-1].Key; j-- {
			opt[j], opt[j-1] = opt[j-1], opt[j]
		}
	}
	return append(fixed, opt...)
}

// Write renders entries in a format.
func Write(w io.Writer, format string, entries []Entry) error {
	switch format {
	case FormatJSONL, "":
		enc := json.NewEncoder(w)
		for _, e := range entries {
			if err := enc.Encode(e); err != nil {
				return err
			}
		}
		return nil
	case FormatCloudEvents:
		enc := json.NewEncoder(w)
		for _, e := range entries {
			if err := enc.Encode(ToCloudEvent(e)); err != nil {
				return err
			}
		}
		return nil
	case FormatOTLP:
		b, err := ToOTLP(entries)
		if err != nil {
			return err
		}
		_, err = w.Write(append(b, '\n'))
		return err
	default:
		return fmt.Errorf("unknown format %q (want jsonl, cloudevents or otlp)", format)
	}
}

// Send posts entries to a collector: OTLP/HTTP JSON to an OTLP logs endpoint
// (…/v1/logs), or a CloudEvents batch (application/cloudevents-batch+json).
func Send(ctx context.Context, client *http.Client, endpoint, format string, headers map[string]string, entries []Entry) error {
	var body []byte
	var ctype string
	switch format {
	case FormatOTLP:
		b, err := ToOTLP(entries)
		if err != nil {
			return err
		}
		body, ctype = b, "application/json"
	case FormatCloudEvents:
		evs := make([]CloudEvent, 0, len(entries))
		for _, e := range entries {
			evs = append(evs, ToCloudEvent(e))
		}
		b, err := json.Marshal(evs)
		if err != nil {
			return err
		}
		body, ctype = b, "application/cloudevents-batch+json"
	default:
		return fmt.Errorf("can only send otlp or cloudevents, not %q", format)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", ctype)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s answered %s: %s", endpoint, resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
