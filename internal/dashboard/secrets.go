package dashboard

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// SecretKey describes one key of a Secret. Value is only filled when the
// caller asked to reveal it; binary values travel base64-encoded.
type SecretKey struct {
	Key    string `json:"key"`
	Size   int    `json:"size"`
	Binary bool   `json:"binary"`
	Value  string `json:"value,omitempty"`
}

// SecretView is a Secret as the key/value editor sees it.
type SecretView struct {
	Namespace       string      `json:"namespace"`
	Name            string      `json:"name"`
	Type            string      `json:"type"`
	ResourceVersion string      `json:"resourceVersion"`
	Immutable       bool        `json:"immutable"`
	Keys            []SecretKey `json:"keys"`
}

// isBinary reports whether a value cannot be shown and edited as text.
func isBinary(b []byte) bool {
	if !utf8.Valid(b) {
		return true
	}
	for _, c := range b {
		if c < 0x20 && c != '\n' && c != '\r' && c != '\t' {
			return true
		}
	}
	return false
}

func secretKey(k string, v []byte, reveal bool) SecretKey {
	sk := SecretKey{Key: k, Size: len(v), Binary: isBinary(v)}
	if reveal {
		if sk.Binary {
			sk.Value = base64.StdEncoding.EncodeToString(v)
		} else {
			sk.Value = string(v)
		}
	}
	return sk
}

// handleSecretGet lists a Secret's keys, decoded. Values stay on the server
// unless reveal=true; the editor reveals one key at a time instead.
func (s *Server) handleSecretGet(w http.ResponseWriter, r *http.Request) {
	sec, err := s.kc(r.Context()).Typed.CoreV1().Secrets(r.PathValue("namespace")).Get(r.Context(), r.PathValue("name"), metav1.GetOptions{})
	if err != nil {
		writeErr(w, statusFor(err), err)
		return
	}
	reveal := r.URL.Query().Get("reveal") == "true"
	v := SecretView{Namespace: sec.Namespace, Name: sec.Name, Type: string(sec.Type), ResourceVersion: sec.ResourceVersion,
		Immutable: sec.Immutable != nil && *sec.Immutable, Keys: []SecretKey{}}
	for k, val := range sec.Data {
		v.Keys = append(v.Keys, secretKey(k, val, reveal))
	}
	sort.Slice(v.Keys, func(i, j int) bool { return v.Keys[i].Key < v.Keys[j].Key })
	writeJSON(w, v)
}

// handleSecretValue reveals one key.
func (s *Server) handleSecretValue(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	sec, err := s.kc(r.Context()).Typed.CoreV1().Secrets(r.PathValue("namespace")).Get(r.Context(), r.PathValue("name"), metav1.GetOptions{})
	if err != nil {
		writeErr(w, statusFor(err), err)
		return
	}
	val, ok := sec.Data[key]
	if !ok {
		writeErr(w, http.StatusNotFound, fmt.Errorf("secret has no key %q", key))
		return
	}
	writeJSON(w, secretKey(key, val, true))
}

// secretEntry is one row of the editor when saving. Keep re-uses the value
// already stored under From (or Key) so values never revealed in the browser
// need not round-trip through it.
type secretEntry struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Binary bool   `json:"binary"` // Value is base64
	Keep   bool   `json:"keep"`
	From   string `json:"from,omitempty"`
}

type secretSave struct {
	ResourceVersion string        `json:"resourceVersion"`
	Entries         []secretEntry `json:"entries"`
}

// handleSecretSave writes the editor's key/value pairs back to the Secret.
// It is an update pinned to the resourceVersion the editor loaded, so a
// concurrent change is a clear 409 instead of a silent overwrite. Only key
// names reach the audit log, never values.
func (s *Server) handleSecretSave(w http.ResponseWriter, r *http.Request) {
	if !s.opts.EnableActions {
		writeErr(w, http.StatusForbidden, errActionsDisabled)
		return
	}
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	var in secretSave
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if in.ResourceVersion == "" {
		writeErr(w, http.StatusBadRequest, errors.New("resourceVersion is required; reload the Secret"))
		return
	}
	secrets := s.kc(r.Context()).Typed.CoreV1().Secrets(ns)
	cur, err := secrets.Get(r.Context(), name, metav1.GetOptions{})
	if err != nil {
		writeErr(w, statusFor(err), err)
		return
	}
	if cur.Immutable != nil && *cur.Immutable {
		writeErr(w, http.StatusBadRequest, errors.New("this Secret is immutable; delete and recreate it to change values"))
		return
	}
	data, err := buildSecretData(cur.Data, in.Entries)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	added, changed, removed := diffKeys(cur.Data, data)
	target := fmt.Sprintf("Secret %s/%s", ns, name)
	if len(added)+len(changed)+len(removed) == 0 {
		writeJSON(w, map[string]any{"result": "unchanged", "resourceVersion": cur.ResourceVersion})
		return
	}
	target += summarizeKeys(added, changed, removed)

	upd := cur.DeepCopy()
	upd.ResourceVersion = in.ResourceVersion
	upd.Data = data
	upd.StringData = nil
	out, err := secrets.Update(r.Context(), upd, metav1.UpdateOptions{FieldManager: fieldManager})
	if apierrors.IsConflict(err) {
		err = errors.New("the Secret was changed by someone else after you opened it; reload to see the latest keys, then re-apply your edits")
		s.audit.record("EditSecret", target, err)
		writeErr(w, http.StatusConflict, err)
		return
	}
	s.audit.record("EditSecret", target, err)
	if err != nil {
		writeErr(w, statusFor(err), err)
		return
	}
	writeJSON(w, map[string]any{"result": "saved", "resourceVersion": out.ResourceVersion, "added": added, "changed": changed, "removed": removed})
}

func buildSecretData(cur map[string][]byte, entries []secretEntry) (map[string][]byte, error) {
	data := make(map[string][]byte, len(entries))
	for _, e := range entries {
		k := strings.TrimSpace(e.Key)
		if msgs := validation.IsConfigMapKey(k); len(msgs) > 0 {
			return nil, fmt.Errorf("invalid key %q: %s", k, strings.Join(msgs, "; "))
		}
		if _, dup := data[k]; dup {
			return nil, fmt.Errorf("duplicate key %q", k)
		}
		switch {
		case e.Keep:
			src := firstNonEmptyStr(e.From, k)
			v, ok := cur[src]
			if !ok {
				return nil, fmt.Errorf("key %q no longer exists in the Secret; reload", src)
			}
			data[k] = v
		case e.Binary:
			v, err := base64.StdEncoding.DecodeString(strings.TrimSpace(e.Value))
			if err != nil {
				return nil, fmt.Errorf("key %q is marked binary but is not valid base64: %v", k, err)
			}
			data[k] = v
		default:
			data[k] = []byte(e.Value)
		}
	}
	return data, nil
}

func diffKeys(before, after map[string][]byte) (added, changed, removed []string) {
	added, changed, removed = []string{}, []string{}, []string{}
	for k, v := range after {
		old, ok := before[k]
		switch {
		case !ok:
			added = append(added, k)
		case !bytes.Equal(old, v):
			changed = append(changed, k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			removed = append(removed, k)
		}
	}
	sort.Strings(added)
	sort.Strings(changed)
	sort.Strings(removed)
	return added, changed, removed
}

func summarizeKeys(added, changed, removed []string) string {
	var parts []string
	for _, p := range []struct {
		label string
		keys  []string
	}{{"added", added}, {"changed", changed}, {"removed", removed}} {
		if len(p.keys) > 0 {
			parts = append(parts, p.label+" "+strings.Join(p.keys, ","))
		}
	}
	return " (keys " + strings.Join(parts, "; ") + ")"
}

// statusFor maps an API error to the HTTP status the UI should see.
func statusFor(err error) int {
	switch {
	case apierrors.IsNotFound(err):
		return http.StatusNotFound
	case apierrors.IsForbidden(err):
		return http.StatusForbidden
	case apierrors.IsConflict(err):
		return http.StatusConflict
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return http.StatusBadRequest
	}
	return http.StatusBadGateway
}
