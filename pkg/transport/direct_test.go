package transport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

func TestFilesV1ConsumerRealBytesAndResume(t *testing.T) {
	for _, size := range []int{3, 16<<20 + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			data := bytes.Repeat([]byte("x"), size)
			hash := sha256.Sum256(data)
			digest := hex.EncodeToString(hash[:])
			file := FileDescriptor{ResourceID: digest, Revision: digest, SHA256: digest, Bytes: int64(size), MediaType: "application/octet-stream"}
			bind := FileBinding{"attachment", digest, digest}
			ref := FileReference{File: file, Visibility: "private", Binding: bind}
			var base string
			var mu sync.Mutex
			confirmed := map[int]FilePart{}
			state := "planned"
			var writes int
			grantParts := map[string]FilePart{}
			send := func(w http.ResponseWriter, val any) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(val)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				path := r.URL.Path
				if strings.HasPrefix(path, "/p/api/") {
					if r.Header.Get("Authorization") != "Bearer synthetic" {
						t.Error("missing isolated API auth")
					}
					switch {
					case path == "/p/api/deployment/v1/identity":
						send(w, FileIdentity{"starry-deployment-v1", "test", "test:fixture", "test", []string{"local"}, "acct"})
					case path == "/p/api/files/v1/tasks" && r.Method == "POST":
						if r.Header.Get("Idempotency-Key") != "intent" {
							t.Error("intent changed")
						}
						layout := FileLayout{Mode: "single"}
						if size > 16<<20 {
							layout = FileLayout{Mode: "multipart", PartBytes: 16 << 20, InitialConcurrency: 3}
						}
						send(w, FilePlan{Protocol: FilesProtocol, TaskID: "task", Scope: FileScope{"test:fixture", "test", FilePrincipal{"account", "acct"}, 1}, File: file, Layout: layout, TaskExpiresAt: 9999999999, FilesBase: base + "/f/"})
					case path == "/p/api/files/v1/tasks/task" && r.Method == "GET":
						parts := []FilePart{}
						for _, part := range confirmed {
							parts = append(parts, part)
						}
						sort.Slice(parts, func(i, j int) bool { return parts[i].Number < parts[j].Number })
						send(w, FileStatus{"task", state, parts, file})
					case path == "/p/api/files/v1/tasks/task/grants":
						var req struct {
							Purpose string
							Part    *FilePart
						}
						json.NewDecoder(r.Body).Decode(&req)
						target := "v1/tasks/task/object"
						if req.Purpose == "seal" {
							target = "v1/tasks/task/seal"
						}
						if req.Part != nil {
							target = fmt.Sprintf("v1/tasks/task/parts/%d", req.Part.Number)
							grantParts[target] = *req.Part
						}
						send(w, FileGrant{"synthetic-transfer", target})
					case path == "/p/api/files/v1/tasks/task/confirm":
						state = "available"
						send(w, FileStatus{"task", state, []FilePart{}, file})
					case path == "/p/api/files/v1/read-grants":
						send(w, FileGrant{"synthetic-transfer", "v1/objects/" + digest + "/" + digest})
					default:
						t.Errorf("unexpected control route %s", path)
						w.WriteHeader(404)
					}
					return
				}
				if r.Header.Get("Authorization") != "Starry-Transfer synthetic-transfer" || r.Header.Get("Cookie") != "" {
					t.Error("file authority leak")
				}
				target := strings.TrimPrefix(path, "/f/")
				if r.Method == "GET" {
					start := 0
					if rangeValue := r.Header.Get("Range"); rangeValue != "" {
						fmt.Sscanf(rangeValue, "bytes=%d-", &start)
						w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
					}
					w.Header().Set("Content-Length", fmt.Sprint(len(data)-start))
					if start > 0 {
						w.WriteHeader(206)
					}
					w.Write(data[start:])
					return
				}
				if r.Method == "POST" {
					send(w, fileReceipt{"synthetic-seal"})
					return
				}
				received, e := io.ReadAll(r.Body)
				if e != nil {
					t.Error(e)
				}
				writes++
				if part, ok := grantParts[target]; ok {
					h := sha256.Sum256(received)
					if int64(len(received)) != part.Bytes || hex.EncodeToString(h[:]) != part.SHA256 {
						t.Error("part digest mismatch")
					}
					confirmed[part.Number] = part
					send(w, part)
				} else {
					if !bytes.Equal(received, data) {
						t.Error("single bytes changed")
					}
					send(w, fileReceipt{"synthetic-object"})
				}
			}))
			defer server.Close()
			base = server.URL
			c, e := NewClient(Config{BackendURL: base + "/p/api/", PublicWebURL: base + "/web/", MediaBase: base + "/media/", FilesBase: base + "/f/", Environment: "test", DeploymentID: "test:fixture", DataRealmID: "test", EntranceID: "custom"})
			if e != nil {
				t.Fatal(e)
			}
			result, e := c.UploadFileV1(context.Background(), "synthetic", "intent", file, bind, bytes.NewReader(data))
			if e != nil || result.State != "available" {
				t.Fatal(result, e)
			}
			initialWrites := writes
			result, e = c.UploadFileV1(context.Background(), "synthetic", "intent", file, bind, bytes.NewReader(data))
			if e != nil || result.State != "available" || writes != initialWrites {
				t.Fatal("resume duplicated bytes", result, e)
			}
			output := filepath.Join(t.TempDir(), "output")
			raw, _ := json.Marshal(ref)
			os.WriteFile(output+".starry-partial.json", raw, 0600)
			os.WriteFile(output+".starry-partial", data[:1], 0600)
			if e := c.DownloadReference(context.Background(), "synthetic", ref, output); e != nil {
				t.Fatal(e)
			}
			got, _ := os.ReadFile(output)
			if !bytes.Equal(got, data) {
				t.Fatal("resumed download differs")
			}
			if c.DownloadReference(context.Background(), "synthetic", ref, output) == nil {
				t.Fatal("output overwritten")
			}
		})
	}
}
func TestFilesTargetAndProductionIsolation(t *testing.T) {
	c, e := NewClient(Config{BackendURL: "https://api.dustarry.cn/api/"})
	if e != nil || c.FilesBase() != "https://files.dustarry.cn/" {
		t.Fatal(c, e)
	}
	c, e = NewClient(Config{BackendURL: "https://selfhost.example/api/"})
	if e != nil || c.FilesBase() != "" {
		t.Fatal("custom fallback", e)
	}
	for _, target := range []string{"https://foreign.invalid/file", "/absolute", "v1/../oops", "v1/x?token=y", "v1/%2f"} {
		if validGrant(FileGrant{"synthetic", target}, target) == nil {
			t.Fatal("unsafe grant", target)
		}
	}
}
func TestFrozenFilesWireVectors(t *testing.T) {
	path := os.Getenv("STARRY_FILES_WIRE_VECTORS")
	if path == "" {
		t.Skip("frozen contract input supplied by gate")
	}
	raw, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	var vectors struct {
		SchemaCases []struct {
			ID   string
			Wire struct {
				Kind  string
				Value json.RawMessage
			}
			Valid bool
		}
	}
	if e = json.Unmarshal(raw, &vectors); e != nil {
		t.Fatal(e)
	}
	count := 0
	for _, c := range vectors.SchemaCases {
		switch c.Wire.Kind {
		case "plan":
			var owner struct {
				Scope struct{ Principal struct{ Kind string } }
			}
			_ = json.Unmarshal(c.Wire.Value, &owner)
			if owner.Scope.Principal.Kind != "account" {
				continue
			}
			var p FilePlan
			got := strictFileJSON(bytes.NewReader(c.Wire.Value), &p) == nil && p.File.valid() && p.Protocol == FilesProtocol && fileID.MatchString(p.TaskID) && ((p.File.Bytes <= singleLimit && p.Layout.Mode == "single") || (p.File.Bytes > singleLimit && p.Layout.Mode == "multipart" && p.Layout.PartBytes >= 10<<20 && p.Layout.PartBytes <= 20<<20 && p.Layout.InitialConcurrency == 3))
			if got != c.Valid {
				t.Fatalf("%s: plan validation differs", c.ID)
			}
			count++
		case "reference":
			var r FileReference
			got := strictFileJSON(bytes.NewReader(c.Wire.Value), &r) == nil && r.valid()
			if got != c.Valid {
				t.Fatalf("%s: reference validation differs", c.ID)
			}
			count++
		}
	}
	if count == 0 {
		t.Fatal("no applicable frozen vectors")
	}
}

type countTransport struct{ calls int }

func (c *countTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.calls++
	return nil, fmt.Errorf("unexpected upstream request")
}
func TestLoopbackOnlyGuardBlocksOfficialBeforeDial(t *testing.T) {
	t.Setenv("STARRY_CLI_TEST_LOOPBACK_ONLY", "1")
	rt := &countTransport{}
	for _, base := range []string{"https://api.dustarry.com/api/", "https://api.dustarry.cn/api/"} {
		c, err := NewClient(Config{BackendURL: base, HTTPClient: &http.Client{Transport: rt}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = c.Request(context.Background(), "GET", "/api/v1/test", "synthetic", nil); err == nil {
			t.Fatal("non-loopback accepted")
		}
	}
	for _, base := range []string{"", "https://dustarry.com/api/", "https://api.dustarry.com/invalid", "https://bad.example/api/?x=1"} {
		if _, err := NewClient(Config{BackendURL: base, HTTPClient: &http.Client{Transport: rt}}); err == nil {
			t.Fatal("bad base accepted", base)
		}
	}
	if rt.calls != 0 {
		t.Fatal("unexpected upstream calls", rt.calls)
	}
}
