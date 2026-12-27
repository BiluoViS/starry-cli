package workspacehost

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type countImportSource struct {
	io.Reader
	read int
}

func (r *countImportSource) Read(p []byte) (int, error) {
	n, e := r.Reader.Read(p)
	r.read += n
	return n, e
}

type fileHost struct {
	missingIngressRoute                                                                                         bool
	mu                                                                                                          sync.Mutex
	paths                                                                                                       []string
	stage, claims                                                                                               int
	cancelOnClaim, cancelled                                                                                    bool
	staged, claimed                                                                                             bool
	reader, wrongCapability, wrongStage, wrongStageComponents, wrongSelection, wrongGrant, dropStage, dropClaim bool
	revision                                                                                                    int64
}

const fixtureBody = "{}"

func (f *fileHost) serve(t *testing.T) (*Client, DraftIntent) {
	t.Helper()
	const grant = "fixture-grant"
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(`{"v":1}`)))
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(fixtureBody)))
	f.revision = 12
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		p := strings.TrimPrefix(r.URL.Path, "/api/workspace/v1/")
		f.paths = append(f.paths, p)
		w.Header().Set(componentHeader, sum)
		w.Header().Set("Content-Type", "application/json")
		if p == "identity" {
			fmt.Fprint(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":{"v":1}}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+grant || f.wrongGrant || f.reader {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":"permission_denied"}`)
			return
		}
		reply := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		cut := func() {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
		}
		receipt := func() {
			result := map[string]any{"file_ingress": 1, "scope": "device_library_draft", "uploaded_to_official": false,
				"device_id": "i", "workspace_id": "w", "generation": 3, "library_key": "local", "target_revision": 12,
				"operation_id": "fixture-op", "state": "not_recorded"}
			if f.claimed || f.cancelled {
				format := "json"
				if f.wrongSelection {
					format = "png"
				}
				result["selection"] = map[string]any{"resource_type": "character", "format": format, "digest": digest, "size": 2, "import_embedded_worldbooks": false}
				if f.cancelled {
					result["state"] = "cancelled_before_start"
				} else {
					result["state"] = "claimed"
					result["result"] = map[string]any{"id": "saved-one", "resource_type": "character", "uploaded_to_official": false}
				}
			}
			reply(result)
		}
		switch p {
		case "file-ingress/capabilities":
			if f.missingIngressRoute {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":"not_found"}`)
				return
			}
			ver := 1
			if f.wrongCapability {
				ver = 2
			}
			reply(map[string]any{"file_ingress": ver, "device_id": "i", "workspace_id": "w", "generation": 3, "library_key": "local",
				"library_revision": f.revision, "max_item_bytes": ImportDraftLimit, "purposes": []string{"characterImport"}})
		case "file-ingress/import-status", "file-ingress/staging-status", "file-ingress/stage", "file-ingress/claim-import":
			var m map[string]any
			if p == "file-ingress/stage" {
				if r.Method != "PUT" || r.ContentLength != 2 || r.Header.Get("Content-Type") != "application/octet-stream" {
					t.Error("incorrect raw selection framing")
				}
				raw, e := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Starry-File-Selection"))
				if e != nil || json.Unmarshal(raw, &m) != nil {
					t.Error("missing confirmed selection metadata")
				}
			} else if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&m) != nil {
				t.Error("invalid intent envelope")
			}
			if m["operation_id"] != "fixture-op" || m["library_key"] != "local" || m["workspace_id"] != "w" ||
				m["device_id"] != "i" || m["target_revision"] != float64(12) || m["generation"] != float64(3) || m["file_ingress"] != float64(1) {
				t.Errorf("selection pins missing for %s: %v", p, m)
			}
			if p != "file-ingress/import-status" && (m["item_id"] != "file" || m["digest"] != digest || m["size"] != float64(2) || m["purpose"] != "characterImport") {
				t.Errorf("staging input not bound to selected bytes: %s", p)
			}
			switch p {
			case "file-ingress/import-status":
				if len(m) != 7 {
					t.Error("lookup must not send file details or confirm a modification")
				}
				receipt()
			case "file-ingress/staging-status":
				if f.staged {
					reply(map[string]any{"staged": true, "lease_id": "fixture-lease"})
				} else {
					reply(map[string]bool{"staged": false})
				}
			case "file-ingress/stage":
				f.stage++
				b, _ := io.ReadAll(io.LimitReader(r.Body, 16))
				if string(b) != fixtureBody {
					t.Error("bytes did not match offline selection")
				}
				f.staged = true
				if f.wrongStageComponents {
					w.Header().Set(componentHeader, strings.Repeat("a", 64))
				}
				if f.dropStage {
					cut()
					return
				}
				reply(map[string]any{"lease_id": "fixture-lease", "device_id": "i", "generation": 3, "digest": digest, "size": 2, "uploaded_to_official": f.wrongStage})
			case "file-ingress/claim-import":
				f.claims++
				if m["confirmed"] != true || m["lease_id"] != "fixture-lease" || m["resource_type"] != "character" ||
					m["format"] != "json" || m["import_embedded_worldbooks"] != false {
					t.Error("claim omitted confirmation and options")
				}
				if f.cancelOnClaim {
					f.cancelled = true
				} else {
					f.claimed = true
					f.revision++
				}
				if f.dropClaim {
					cut()
					return
				}
				receipt()
			}
		default:
			t.Errorf("unapproved or retired device route %s", p)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(h.Close)
	c, e := New(Config{h.URL, "w", "i", sum})
	if e != nil {
		t.Fatal(e)
	}
	return c, DraftIntent{Target: DraftTarget{1, "w", "i", 3, "local", 12}, Type: "character",
		Format: "json", OperationID: "fixture-op", SHA256: digest, Size: 2, Confirmed: true}
}

func TestDraftIngressStopsBeforeReadingOrWritingUntilConfirmedAndAuthorized(t *testing.T) {
	for _, tc := range []string{"confirmation", "read-only", "capability", "library-change", "account-scope", "component"} {
		t.Run(tc, func(t *testing.T) {
			f := &fileHost{}
			c, in := f.serve(t)
			f.mu.Lock()
			switch tc {
			case "confirmation":
				in.Confirmed = false
			case "read-only":
				f.reader = true
			case "capability":
				f.wrongCapability = true
			case "library-change":
				f.revision++
			case "account-scope":
				in.Target.LibraryKey = "account:fixture"
			case "component":
				c.cfg.ComponentsDigest = strings.Repeat("a", 64)
			}
			f.mu.Unlock()
			source := &countImportSource{Reader: strings.NewReader(fixtureBody)}
			if _, e := c.ImportDraft(context.Background(), "fixture-grant", in, source, 2); e == nil {
				t.Fatal("untrusted import accepted")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if source.read != 0 || f.stage != 0 || f.claims != 0 {
				t.Fatal("source read or mutation escaped the confirmation preflight")
			}
			if (tc == "confirmation" || tc == "account-scope") && len(f.paths) != 0 {
				t.Fatal("requested Host before validating intent")
			}
		})
	}
}

func TestDraftIngressLostStageAndClaimRecoverOriginalOperationOnce(t *testing.T) {
	f := &fileHost{dropStage: true, dropClaim: true}
	c, in := f.serve(t)
	got, e := c.ImportDraft(context.Background(), "fixture-grant", in, strings.NewReader(fixtureBody), 2)
	if e != nil || got.ID != "saved-one" || got.Uploaded {
		t.Fatalf("lost receipt: %v %v", got, e)
	}
	view, e := c.ImportDraftStatus(context.Background(), "fixture-grant", in)
	if e != nil || view.Result == nil || view.Result.ID != got.ID {
		t.Fatalf("old revision readback failed: %+v %v", view, e)
	}
	wrong := in
	wrong.Format = "png"
	if _, e = c.ImportDraftStatus(context.Background(), "fixture-grant", wrong); e == nil {
		t.Fatal("wrong selection claimed another operation")
	}
	if _, e = c.ImportDraftStatus(context.Background(), "other-writer", in); e == nil {
		t.Fatal("other grant got original operation")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stage != 1 || f.claims != 1 {
		t.Fatalf("automatic retransmission: stage=%d claim=%d", f.stage, f.claims)
	}
}

func TestDraftIngressCorruptSourceOrCloudStageNeverClaims(t *testing.T) {
	for _, tc := range []struct {
		source     string
		wrongStage bool
	}{{"[]", false}, {"{", false}, {"{}!", false}, {fixtureBody, true}} {
		f := &fileHost{wrongStage: tc.wrongStage}
		c, in := f.serve(t)
		if _, e := c.ImportDraft(context.Background(), "fixture-grant", in, strings.NewReader(tc.source), 2); e == nil {
			t.Fatal("untrusted selection accepted")
		}
		f.mu.Lock()
		stage, claim := f.stage, f.claims
		f.mu.Unlock()
		if claim != 0 || (!tc.wrongStage && stage != 0) {
			t.Fatal("invalid selection crossed the write boundary")
		}
	}
}

func TestDraftIngressExplicitComponentMismatchCannotBeRecoveredAsSuccess(t *testing.T) {
	f := &fileHost{wrongStageComponents: true}
	c, in := f.serve(t)
	if _, err := c.ImportDraft(context.Background(), "fixture-grant", in, strings.NewReader(fixtureBody), 2); err == nil || !strings.Contains(err.Error(), "components") {
		t.Fatalf("component mismatch did not fail closed: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.claims != 0 || f.paths[len(f.paths)-1] != "file-ingress/stage" {
		t.Fatal("attempted recovery after an explicitly mismatched Host response")
	}
}

func TestDraftImportReportsVersionBeforePayloadWithoutHidingPermissionErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		host *fileHost
		code string
	}{
		{"old-host-missing-ingress", &fileHost{missingIngressRoute: true}, "file_ingress_v1_required"},
		{"unsupported-protocol", &fileHost{wrongCapability: true}, "file_ingress_v1_required"},
		{"ordinary-grant-denial", &fileHost{wrongGrant: true}, "permission_denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.host
			c, in := f.serve(t)
			source := &countImportSource{Reader: strings.NewReader(fixtureBody)}
			_, err := c.ImportDraft(context.Background(), "fixture-grant", in, source, 2)
			if err == nil || err.Error() != tc.code {
				t.Fatalf("capability classification: got %v, want %s", err, tc.code)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if source.read != 0 || f.stage != 0 || f.claims != 0 {
				t.Fatal("refused preflight must not consume a byte or stage a file")
			}
		})
	}
}

func TestDraftIngressCancellationAfterClaimResponseIsTerminal(t *testing.T) {
	for _, tc := range []struct {
		name        string
		dropClaim   bool
		wantLookups int
	}{{"returned_cancellation", false, 1}, {"lost_reply_readback_cancellation", true, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fileHost{cancelOnClaim: true, dropClaim: tc.dropClaim}
			c, in := f.serve(t)
			got, err := c.ImportDraft(context.Background(), "fixture-grant", in, strings.NewReader(fixtureBody), 2)
			if err == nil || !strings.Contains(err.Error(), "cancelled") ||
				!strings.Contains(err.Error(), "do not resend") || got != (DraftReceipt{}) {
				t.Errorf("definite cancellation was not terminal: receipt=%+v err=%v", got, err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			lookups := 0
			for _, path := range f.paths {
				if path == "file-ingress/import-status" {
					lookups++
				}
			}
			if f.stage != 1 || f.claims != 1 || f.claimed || !f.cancelled || lookups != tc.wantLookups {
				t.Errorf("unexpected call after cancellation: stage=%d claim=%d claimed=%t cancellation=%t lookups=%d",
					f.stage, f.claims, f.claimed, f.cancelled, lookups)
			}
		})
	}
}
