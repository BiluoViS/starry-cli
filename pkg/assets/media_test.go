package assets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

func TestMediaFileUploadAndCASReplayUsesSameHandle(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("p", 100))
	sum := sha256.Sum256(png)
	digest := hex.EncodeToString(sum[:])
	id := "12345678-1234-4234-8234-123456789abc"
	uploaded, registrations, completed := 0, 0, 0
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.URL.Path != "/uploads/ticket" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("invalid edge request or leaked credential")
		}
		got, _ := io.ReadAll(r.Body)
		if !bytes.Equal(got, png) || r.ContentLength != int64(len(png)) || r.Header.Get("Content-Type") != "image/png" {
			t.Error("binary upload changed")
		}
		uploaded++
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"success":true,"data":{"sha256":%q,"byte_size":%d,"receipt":"receipt"}}`, digest, len(png))
	}))
	defer edge.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer delegated" {
			t.Error("lost credential")
		}
		switch {
		case r.Method == "GET":
			if completed == 0 {
				w.WriteHeader(404)
				io.WriteString(w, `{"success":false,"error":{"code":"cas.blob_not_found"}}`)
			} else {
				fmt.Fprintf(w, `{"success":true,"data":{"sha256":%q,"byte_size":%d}}`, digest, len(png))
			}
		case r.Method == "POST":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if strings.HasSuffix(r.URL.Path, "/prepare") {
				if body["media_type"] != "image/png" || body["byte_size"] != float64(len(png)) {
					t.Error("bad prepare")
				}
				fmt.Fprintf(w, `{"success":true,"data":{"upload_url":%q,"method":"PUT","ticket":"ticket"}}`, edge.URL+"/uploads/ticket")
				return
			}
			if strings.HasSuffix(r.URL.Path, "/complete") {
				if body["ticket"] != "ticket" || body["receipt"] != "receipt" {
					t.Error("bad complete")
				}
				completed++
				fmt.Fprintf(w, `{"success":true,"data":{"sha256":%q,"byte_size":%d}}`, digest, len(png))
				return
			}
			if body["sha256"] != digest || body["client_mutation_id"] != "stable-media" {
				t.Error("registration key changed")
			}
			registrations++
			fmt.Fprintf(w, `{"success":true,"data":{"asset_id":%q,"sha256":%q}}`, id, digest)
		}
	}))
	defer server.Close()
	client, _ := transport.NewClient(transport.Config{BackendURL: server.URL, CASDirectUploadOrigin: edge.URL})
	file := filepath.Join(t.TempDir(), "avatar.png")
	os.WriteFile(file, png, 0600)
	for range 2 {
		out, err := UploadFile(context.Background(), client, "delegated", file, "stable-media")
		if err != nil || out["data"].(map[string]any)["asset_id"] != id {
			t.Fatal(out, err)
		}
	}
	if uploaded != 1 || completed != 1 || registrations != 2 {
		t.Fatal(uploaded, completed, registrations)
	}
	for _, raw := range []string{
		`{"file":"/etc/passwd"}`, `{"url":"https://example.com/a.png"}`,
		`{"sha256":"bad","mediaType":"image/png","byteSize":1,"requestKey":"x"}`,
	} {
		if _, err := Media(context.Background(), client, "delegated", "assets_finalize_upload", json.RawMessage(raw)); err == nil {
			t.Fatal("accepted untrusted handle")
		}
	}
}

func TestMediaDownloadRejectsRedirectAndHashMismatchWithoutPartialOutput(t *testing.T) {
	data := []byte("media payload")
	hash := sha256.Sum256(data)
	digest := hex.EncodeToString(hash[:])
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("credentials leaked to media host")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/bytes", 302)
			return
		}
		w.Write(data)
	}))
	defer target.Close()
	jar, _ := cookiejar.New(nil)
	origin, _ := url.Parse(target.URL)
	jar.SetCookies(origin, []*http.Cookie{{Name: "session", Value: "test-only", Path: "/"}})
	client, _ := transport.NewClient(transport.Config{BackendURL: target.URL, HTTPClient: &http.Client{Jar: jar}})
	dir := t.TempDir()
	file := filepath.Join(dir, "media.bin")
	for _, input := range []struct{ path, hash string }{{"/redirect", digest}, {"/bytes", strings.Repeat("0", 64)}} {
		if DownloadURL(context.Background(), client, target.URL+input.path, input.hash, "", file) == nil {
			t.Fatal("bad download accepted")
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatal("partial output exposed")
		}
	}
	if err := DownloadURL(context.Background(), client, target.URL+"/bytes", digest, "", file); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(file)
	if !bytes.Equal(got, data) {
		t.Fatal("media changed")
	}
	if err := DownloadURL(context.Background(), client, target.URL+"/bytes", digest, "", file); err == nil {
		t.Fatal("existing output overwritten")
	}
}

func TestPublishedMediaDownloadDistinguishesAbsentInvalidAndIncompleteLists(t *testing.T) {
	const revision = "12345678-1234-4234-8234-123456789abc"
	const fileRef = "12345678-1234-4234-8234-123456789abd"
	const otherRef = "12345678-1234-4234-8234-123456789abe"
	const mediaAsset = "12345678-1234-4234-8234-123456789abf"
	const base = "/api/v1/reading/assets/character/1000/dragon/media"
	const complete = `{"hasMore":false,"nextCursor":"","endReason":"complete"}`
	png := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("p", 100))
	digest := fmt.Sprintf("%x", sha256.Sum256(png))
	for _, tt := range []struct {
		name, wantError, specialPage string
		pageCalls, filePage          int
		wrongRevision, wrongAsset    bool
	}{
		{name: "later original", pageCalls: 2, filePage: 2, specialPage: complete},
		{name: "original on final allowed page", pageCalls: 512, filePage: 512, specialPage: complete},
		{name: "authoritatively absent", pageCalls: 512, specialPage: complete, wantError: "media reference not in fixed revision"},
		{name: "budget exhausted", pageCalls: 512, wantError: "media pagination exceeds limit"},
		{name: "adjacent loop", pageCalls: 2, specialPage: `{"hasMore":true,"nextCursor":"1","endReason":"limit"}`, wantError: "invalid media continuation"},
		{name: "nonadjacent loop", pageCalls: 3, specialPage: `{"hasMore":true,"nextCursor":"1","endReason":"limit"}`, wantError: "invalid media continuation"},
		{name: "missing page", pageCalls: 1, specialPage: `null`, wantError: "invalid_page"},
		{name: "wrong termination", pageCalls: 1, specialPage: `{"hasMore":false,"nextCursor":"","endReason":"limit"}`, wantError: "invalid_page"},
		{name: "matching file in invalid page", pageCalls: 1, filePage: 1, specialPage: `{"hasMore":true,"nextCursor":"1","endReason":"complete"}`, wantError: "invalid_page"},
		{name: "list from a different revision", pageCalls: 1, filePage: 1, wrongRevision: true, wantError: "invalid media list"},
		{name: "delivery for a different asset", pageCalls: 1, filePage: 1, wrongAsset: true, wantError: "invalid media delivery"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			listCalls, deliveryCalls, byteCalls := 0, 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Error("media download must be read-only", r.Method)
				}
				if r.URL.Path != "/bytes" && (r.URL.Query().Get("revision") != revision || r.Header.Get("Authorization") != "Bearer delegated") {
					t.Error("lost fixed revision or credential", r.URL)
				}
				switch r.URL.Path {
				case base:
					wantCursor := ""
					if listCalls > 0 {
						wantCursor = fmt.Sprint(listCalls)
					}
					listCalls++
					if r.URL.Query().Get("cursor") != wantCursor || listCalls > tt.pageCalls {
						t.Error("unexpected continuation", r.URL, listCalls)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					page := fmt.Sprintf(`{"hasMore":true,"nextCursor":"%d","endReason":"limit"}`, listCalls)
					if listCalls == tt.pageCalls && tt.specialPage != "" {
						page = tt.specialPage
					}
					id := otherRef
					if listCalls == tt.filePage {
						id = fileRef
					}
					responseRevision := revision
					if tt.wrongRevision {
						responseRevision = otherRef
					}
					fmt.Fprintf(w, `{"success":true,"data":{"revision":{"revision_id":%q},"items":[{"file_ref_id":%q,"media_asset_id":%q,"sha256":%q,"mime_type":"image/png"}],"page":%s}}`, responseRevision, id, mediaAsset, digest, page)
				case base + "/" + fileRef:
					deliveryCalls++
					asset := mediaAsset
					if tt.wrongAsset {
						asset = otherRef
					}
					fmt.Fprintf(w, `{"success":true,"data":{"fileRefId":%q,"mediaAssetId":%q,"href":%q}}`, fileRef, asset, "http://"+r.Host+"/bytes")
				case "/bytes":
					byteCalls++
					if r.Header.Get("Authorization") != "" {
						t.Error("credential leaked to media host")
					}
					w.Write(png)
				default:
					t.Error("unexpected request", r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			client, _ := transport.NewClient(transport.Config{BackendURL: server.URL})
			output := filepath.Join(t.TempDir(), "original.png")
			_, err := Download(t.Context(), client, "delegated", DownloadInput{
				Source: "published", Type: "character", Owner: "1000", Slug: "dragon", Revision: revision, FileRefID: fileRef, Output: output,
			})
			if tt.wantError == "" {
				got, readErr := os.ReadFile(output)
				if err != nil || deliveryCalls != 1 || byteCalls != 1 || readErr != nil || !bytes.Equal(got, png) {
					t.Fatalf("original not delivered: %v, delivery=%d, bytes=%d, read error=%v", err, deliveryCalls, byteCalls, readErr)
				}
			} else {
				wantDeliveryCalls := 0
				if tt.wrongAsset {
					wantDeliveryCalls = 1
				}
				if err == nil || err.Error() != tt.wantError || deliveryCalls != wantDeliveryCalls || byteCalls != 0 {
					t.Fatalf("expected %q without delivery; got %v, delivery=%d, bytes=%d", tt.wantError, err, deliveryCalls, byteCalls)
				}
				if _, statErr := os.Stat(output); !os.IsNotExist(statErr) {
					t.Fatal("failed download left output", statErr)
				}
			}
			if listCalls != tt.pageCalls {
				t.Fatalf("got %d list calls, want %d", listCalls, tt.pageCalls)
			}
		})
	}
}

func TestWorkspaceMediaDownloadBindsRoleBeforeBytes(t *testing.T) {
	const resource = "12345678-1234-4234-8234-123456789abc"
	const asset = "12345678-1234-4234-8234-123456789abd"
	const controlPath = "/api/v1/reading/catalog/characters/" + resource + "/media/avatar"
	data := []byte("ordinary synthetic media bytes")
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	for _, tt := range []struct {
		name, role string
		want       bool
	}{
		{"matching role", "avatar", true},
		{"different role", "cover", false},
		{"missing role", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var controlCalls, byteCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case controlPath:
					controlCalls.Add(1)
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer delegated" {
						t.Error("unexpected workspace media control request")
					}
					fmt.Fprintf(w, `{"success":true,"data":{"role":%q,"hash":%q,"assetId":%q,"href":%q}}`, tt.role, digest, asset, "http://"+r.Host+"/bytes")
				case "/bytes":
					byteCalls.Add(1)
					if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
						t.Error("credentials sent to media bytes endpoint")
					}
					w.Write(data)
				default:
					t.Error("unexpected media request", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			client, err := transport.NewClient(transport.Config{BackendURL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(t.TempDir(), "bytes.bin")
			_, err = Download(t.Context(), client, "delegated", DownloadInput{
				Source: "workspace", Type: "character", ID: resource, MediaRole: "avatar", Output: output,
			})
			if controlCalls.Load() != 1 {
				t.Fatal("expected exact one media control read")
			}
			if tt.want {
				got, readErr := os.ReadFile(output)
				if err != nil || byteCalls.Load() != 1 || readErr != nil || !bytes.Equal(got, data) {
					t.Fatalf("matching role did not preserve bytes: %v, calls=%d", err, byteCalls.Load())
				}
			} else {
				if err == nil || err.Error() != "invalid media delivery" || byteCalls.Load() != 0 {
					t.Fatalf("unbound workspace role: err=%v, byte calls=%d", err, byteCalls.Load())
				}
				if _, err := os.Stat(output); !os.IsNotExist(err) {
					t.Fatal("unbound role exposed output")
				}
			}
		})
	}
}
func TestDirectMediaRejectsUnsafePlansAndUnverifiedReceipts(t *testing.T) {
	for _, scenario := range []string{"wrong_origin", "query", "redirect", "wrong_hash", "wrong_size", "missing_receipt", "complete_failure"} {
		t.Run(scenario, func(t *testing.T) {
			png := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("p", 100))
			sum := sha256.Sum256(png)
			digest := hex.EncodeToString(sum[:])
			completed, registered, edgeCalls := 0, 0, 0
			edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				edgeCalls++
				if r.Header.Get("Authorization") != "" {
					t.Error("credential leaked")
				}
				if scenario == "redirect" {
					http.Redirect(w, r, "/other", 307)
					return
				}
				hash, size, receipt := digest, len(png), "receipt"
				if scenario == "wrong_hash" {
					hash = strings.Repeat("0", 64)
				}
				if scenario == "wrong_size" {
					size++
				}
				if scenario == "missing_receipt" {
					receipt = ""
				}
				fmt.Fprintf(w, `{"success":true,"data":{"sha256":%q,"byte_size":%d,"receipt":%q}}`, hash, size, receipt)
			}))
			defer edge.Close()
			control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == "GET":
					w.WriteHeader(404)
					io.WriteString(w, `{"success":false,"error":{"code":"cas.blob_not_found"}}`)
				case strings.HasSuffix(r.URL.Path, "/prepare"):
					href := edge.URL + "/uploads/ticket"
					if scenario == "wrong_origin" {
						href = "https://unapproved.example/uploads/ticket"
					}
					if scenario == "query" {
						href += "?extra=1"
					}
					fmt.Fprintf(w, `{"success":true,"data":{"upload_url":%q,"method":"PUT","ticket":"ticket"}}`, href)
				case strings.HasSuffix(r.URL.Path, "/complete"):
					completed++
					w.WriteHeader(503)
					io.WriteString(w, `{"success":false,"error":{"code":"cas.unavailable"}}`)
				default:
					registered++
					t.Error("unverified blob registered")
				}
			}))
			defer control.Close()
			client, _ := transport.NewClient(transport.Config{BackendURL: control.URL, CASDirectUploadOrigin: edge.URL})
			file := filepath.Join(t.TempDir(), "image.png")
			os.WriteFile(file, png, 0600)
			if _, err := UploadFile(context.Background(), client, "secret", file, "intent"); err == nil {
				t.Fatal("unsafe upload succeeded")
			}
			if registered != 0 || (scenario != "complete_failure" && completed != 0) ||
				((scenario == "wrong_origin" || scenario == "query") && edgeCalls != 0) || edgeCalls > 1 {
				t.Fatal("unexpected follow-up", completed, registered, edgeCalls)
			}
		})
	}
}
