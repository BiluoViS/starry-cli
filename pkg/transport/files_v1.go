package transport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

const singleLimit int64 = 16 << 20
const maxParts = 10000
const FilesProtocol = "starry-files-v1"

var fileID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$`)
var digestID = regexp.MustCompile(`^[a-f0-9]{64}$`)
var mimeID = regexp.MustCompile(`^[a-z0-9!#$&^_.+-]+/[a-z0-9!#$&^_.+-]+$`)

type FileIdentity struct {
	Protocol     string   `json:"protocol"`
	Environment  string   `json:"environment"`
	DeploymentID string   `json:"deploymentId"`
	RealmID      string   `json:"dataRealmId"`
	Regions      []string `json:"allowedRegions"`
	AccountID    string   `json:"accountId"`
}
type FileDescriptor struct {
	ResourceID string `json:"resourceId"`
	Revision   string `json:"revision"`
	SHA256     string `json:"sha256"`
	Bytes      int64  `json:"bytes"`
	MediaType  string `json:"mediaType"`
}
type FileBinding struct {
	Kind     string `json:"kind"`
	TargetID string `json:"targetId"`
	Revision string `json:"revision"`
}
type FileReference struct {
	File         FileDescriptor `json:"file"`
	Visibility   string         `json:"visibility"`
	Binding      FileBinding    `json:"binding"`
	RelativePath string         `json:"relativePath,omitempty"`
}
type FilePrincipal struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
type FileScope struct {
	DeploymentID string        `json:"deploymentId"`
	RealmID      string        `json:"dataRealmId"`
	Principal    FilePrincipal `json:"principal"`
	Epoch        int64         `json:"epoch"`
}
type FileLayout struct {
	Mode               string `json:"mode"`
	PartBytes          int64  `json:"partBytes,omitempty"`
	InitialConcurrency int    `json:"initialConcurrency,omitempty"`
}
type FilePart struct {
	Number int    `json:"number"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}
type FilePlan struct {
	Protocol      string         `json:"protocol"`
	TaskID        string         `json:"taskId"`
	Scope         FileScope      `json:"scope"`
	File          FileDescriptor `json:"file"`
	Layout        FileLayout     `json:"layout"`
	TaskExpiresAt int64          `json:"taskExpiresAt"`
	FilesBase     string         `json:"filesBase"`
}
type FileStatus struct {
	TaskID    string         `json:"taskId"`
	State     string         `json:"state"`
	Confirmed []FilePart     `json:"confirmed"`
	File      FileDescriptor `json:"file"`
}
type FileGrant struct {
	Grant  string `json:"grant"`
	Target string `json:"target"`
}
type fileReceipt struct {
	Receipt string `json:"receipt"`
}

func (f FileDescriptor) valid() bool {
	return fileID.MatchString(f.ResourceID) && fileID.MatchString(f.Revision) && digestID.MatchString(f.SHA256) && f.Bytes >= 0 && f.Bytes <= 9007199254740991 && mimeID.MatchString(f.MediaType)
}
func (b FileBinding) valid() bool {
	switch b.Kind {
	case "catalog-snapshot", "skill-member", "admin-preview", "captcha", "attachment", "media":
	default:
		return false
	}
	return fileID.MatchString(b.TargetID) && fileID.MatchString(b.Revision)
}
func (r FileReference) valid() bool {
	if !r.File.valid() || !r.Binding.valid() || (r.Visibility != "private" && r.Visibility != "published") {
		return false
	}
	if r.RelativePath != "" {
		if strings.ContainsAny(r.RelativePath, `\:%`+"\x00") || len(r.RelativePath) > 2048 {
			return false
		}
		for _, part := range strings.Split(r.RelativePath, "/") {
			if part == "" || part == "." || part == ".." {
				return false
			}
		}
	}
	return true
}
func strictFileJSON(r io.Reader, v any) error {
	raw, err := io.ReadAll(io.LimitReader(r, (4<<20)+1))
	if err != nil || len(raw) > 4<<20 {
		return errors.New("invalid files response length")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return errors.New("invalid files response")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return errors.New("invalid files response tail")
	}
	return nil
}
func validRelative(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsAny(rel, "\\:%?#\r\n\t ") {
		return false
	}
	for _, p := range strings.Split(rel, "/") {
		if p == "" || p == "." || p == ".." {
			return false
		}
	}
	return true
}
func (b *Client) fileControl(ctx context.Context, method, relative, token, key string, body, v any) error {
	if b.apiBase == "" || b.filesBase == "" || token == "" {
		return errors.New("explicit Files deployment required")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		if len(raw) > 64<<10 {
			return errors.New("file control metadata too large")
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.apiBase+relative, reader)
	if err != nil {
		return err
	}
	req.GetBody = nil
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	cli := *b.client
	cli.Jar = nil
	resp, err := cli.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return NewAPIError(503, "gate_unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fileError(resp)
	}
	return strictFileJSON(resp.Body, v)
}
func fileError(resp *http.Response) error {
	var e struct{ Protocol, Code, RequestID string }
	if strictFileJSON(resp.Body, &e) != nil || e.Protocol != FilesProtocol || !fileID.MatchString(e.Code) {
		return NewAPIError(resp.StatusCode, "files_request_failed")
	}
	return NewAPIError(resp.StatusCode, e.Code)
}
func (b *Client) VerifyFilesIdentity(ctx context.Context, token string) (FileIdentity, error) {
	var id FileIdentity
	if err := b.fileControl(ctx, "GET", "deployment/v1/identity", token, "", nil, &id); err != nil {
		return id, err
	}
	if id.Protocol != "starry-deployment-v1" || id.Environment != b.environment || id.DeploymentID != b.deployment || id.RealmID != b.realm || !fileID.MatchString(id.AccountID) {
		return id, errors.New("deployment or account identity mismatch")
	}
	want := b.entrance
	if want == "custom" {
		want = "local"
	}
	found := false
	seen := map[string]bool{}
	for _, r := range id.Regions {
		if seen[r] || (r != "local" && r != "cn" && r != "global") || (b.deployment == "production:official") == (r == "local") {
			return id, errors.New("invalid region grant")
		}
		seen[r] = true
		if r == want {
			found = true
		}
	}
	if !found {
		return id, errors.New("region not granted")
	}
	return id, nil
}
func (b *Client) CreateFileTask(ctx context.Context, token, key string, file FileDescriptor, binding FileBinding) (FilePlan, error) {
	var p FilePlan
	if !file.valid() || !binding.valid() || key == "" {
		return p, errors.New("invalid transfer intent")
	}
	id, err := b.VerifyFilesIdentity(ctx, token)
	if err != nil {
		return p, err
	}
	err = b.fileControl(ctx, "POST", "files/v1/tasks?entranceId="+b.entrance, token, key, map[string]any{"file": file, "binding": binding, "purpose": "upload"}, &p)
	if err != nil {
		return p, err
	}
	if p.Protocol != FilesProtocol || !fileID.MatchString(p.TaskID) || p.File != file || p.FilesBase != b.filesBase || p.Scope.DeploymentID != id.DeploymentID || p.Scope.RealmID != id.RealmID || p.Scope.Principal.Kind != "account" || p.Scope.Principal.ID != id.AccountID || p.Scope.Epoch < 0 || p.TaskExpiresAt <= 0 {
		return p, errors.New("invalid file plan")
	}
	if file.Bytes <= singleLimit {
		if p.Layout.Mode != "single" || p.Layout.PartBytes != 0 || p.Layout.InitialConcurrency != 0 {
			return p, errors.New("invalid single layout")
		}
	} else if p.Layout.Mode != "multipart" || p.Layout.PartBytes < 10<<20 || p.Layout.PartBytes > 20<<20 || p.Layout.InitialConcurrency != 3 || (file.Bytes-1)/p.Layout.PartBytes+1 > maxParts {
		return p, errors.New("invalid multipart layout")
	}
	return p, nil
}
func (b *Client) FileTaskStatus(ctx context.Context, token, task string) (FileStatus, error) {
	var s FileStatus
	if !fileID.MatchString(task) {
		return s, errors.New("invalid task id")
	}
	err := b.fileControl(ctx, "GET", "files/v1/tasks/"+task, token, "", nil, &s)
	if err != nil {
		return s, err
	}
	if s.TaskID != task || !s.File.valid() || s.Confirmed == nil {
		return s, errors.New("invalid task status")
	}
	switch s.State {
	case "planned", "transferring", "verifying", "verified", "available", "rejected", "cancelled", "expired", "revoked":
	default:
		return s, errors.New("invalid task state")
	}
	last := 0
	for _, part := range s.Confirmed {
		if part.Number <= last || part.Number > maxParts || part.Bytes < 1 || part.Bytes > 20<<20 || !digestID.MatchString(part.SHA256) {
			return s, errors.New("invalid confirmed part")
		}
		last = part.Number
	}
	return s, nil
}
func (b *Client) CancelFileTask(ctx context.Context, token, task string) error {
	if _, err := b.VerifyFilesIdentity(ctx, token); err != nil {
		return err
	}
	if !fileID.MatchString(task) {
		return errors.New("invalid task id")
	}
	var s FileStatus
	return b.fileControl(ctx, "DELETE", "files/v1/tasks/"+task, token, "", nil, &s)
}
func (b *Client) TaskGrant(ctx context.Context, token, task, purpose, method string, part *FilePart) (FileGrant, error) {
	var g FileGrant
	if !fileID.MatchString(task) {
		return g, errors.New("invalid task id")
	}
	body := map[string]any{"purpose": purpose, "method": method, "entranceId": b.entrance}
	expected := "v1/tasks/" + task + "/"
	switch purpose {
	case "put-object":
		if method != "PUT" || part != nil {
			return g, errors.New("invalid grant purpose")
		}
		expected += "object"
	case "put-part":
		if method != "PUT" || part == nil || part.Number < 1 || part.Number > maxParts || part.Bytes < 1 || part.Bytes > 20<<20 || !digestID.MatchString(part.SHA256) {
			return g, errors.New("invalid part grant")
		}
		body["part"] = part
		expected += fmt.Sprintf("parts/%d", part.Number)
	case "seal":
		if method != "POST" || part != nil {
			return g, errors.New("invalid seal grant")
		}
		expected += "seal"
	default:
		return g, errors.New("invalid grant purpose")
	}
	err := b.fileControl(ctx, "POST", "files/v1/tasks/"+task+"/grants", token, "", body, &g)
	if err == nil {
		err = validGrant(g, expected)
	}
	return g, err
}
func validGrant(g FileGrant, expected string) error {
	if g.Target != expected || !validRelative(g.Target) || len(g.Grant) < 1 || len(g.Grant) > 16384 || strings.ContainsAny(g.Grant, " \r\n\t") {
		return errors.New("invalid exact transfer grant")
	}
	return nil
}
func (b *Client) ReadGrant(ctx context.Context, token string, ref FileReference, method string) (FileGrant, error) {
	var g FileGrant
	if !ref.valid() || (method != "GET" && method != "HEAD") {
		return g, errors.New("invalid read reference")
	}
	err := b.fileControl(ctx, "POST", "files/v1/read-grants", token, "", map[string]any{"reference": ref, "method": method, "entranceId": b.entrance}, &g)
	if err == nil {
		err = validGrant(g, "v1/objects/"+ref.File.ResourceID+"/"+ref.File.Revision)
	}
	return g, err
}
func (b *Client) fileStream(ctx context.Context, method string, g FileGrant, media string, size int64, body io.Reader, headers map[string]string) (*http.Response, error) {
	if b.filesBase == "" || !validRelative(g.Target) || g.Grant == "" || strings.ContainsAny(g.Grant, "\r\n ") {
		return nil, errors.New("invalid transfer target")
	}
	req, err := http.NewRequestWithContext(ctx, method, b.filesBase+g.Target, body)
	if err != nil {
		return nil, err
	}
	req.GetBody = nil
	req.ContentLength = size
	req.Header.Set("Authorization", "Starry-Transfer "+g.Grant)
	if media != "" {
		req.Header.Set("Content-Type", media)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	cli := *b.client
	cli.Jar = nil
	cli.Timeout = 0
	resp, err := cli.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, NewAPIError(503, "gate_unavailable")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return nil, fileError(resp)
	}
	return resp, nil
}
func (b *Client) SendGrant(ctx context.Context, method string, g FileGrant, media string, size int64, body io.Reader, result any) error {
	resp, err := b.fileStream(ctx, method, g, media, size, body, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return strictFileJSON(resp.Body, result)
}
func (b *Client) ConfirmFileTask(ctx context.Context, token, task, receipt string) (FileStatus, error) {
	var status FileStatus
	if !fileID.MatchString(task) || receipt == "" || len(receipt) > 16384 {
		return status, errors.New("invalid transfer receipt")
	}
	err := b.fileControl(ctx, "POST", "files/v1/tasks/"+task+"/confirm", token, "", map[string]string{"receipt": receipt}, &status)
	if err == nil && status.TaskID != task {
		err = errors.New("invalid confirm status")
	}
	return status, err
}
func terminalFileState(state string) bool {
	return state == "cancelled" || state == "rejected" || state == "revoked" || state == "expired"
}
func (b *Client) WaitFileAvailable(ctx context.Context, token string, p FilePlan) (FileStatus, error) {
	for {
		s, e := b.FileTaskStatus(ctx, token, p.TaskID)
		if e != nil {
			return s, e
		}
		if s.File != p.File {
			return s, errors.New("file identity changed")
		}
		if s.State == "available" {
			return s, nil
		}
		if terminalFileState(s.State) {
			return s, errors.New("file task terminal")
		}
		if s.State != "verifying" && s.State != "verified" {
			return s, errors.New("file upload not confirmed; retry with same intent")
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return s, ctx.Err()
		case <-timer.C:
		}
	}
}
func hashSection(r io.ReaderAt, off, size int64) (string, error) {
	h := sha256.New()
	n, e := io.Copy(h, io.NewSectionReader(r, off, size))
	if e != nil || n != size {
		return "", errors.New("local file changed")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func (b *Client) UploadFileV1(ctx context.Context, token, key string, f FileDescriptor, binding FileBinding, source io.ReaderAt) (FileStatus, error) {
	// An explicit expiry is distinct from an unknown transport or authority error.
	// Re-enter at the stable intent and authoritative confirmed-part status only.
	result, err := b.uploadFileV1Once(ctx, token, key, f, binding, source)
	var api *APIError
	if errors.As(err, &api) && api.Code == "grant_expired" && ctx.Err() == nil {
		return b.uploadFileV1Once(ctx, token, key, f, binding, source)
	}
	return result, err
}
func (b *Client) uploadFileV1Once(ctx context.Context, token, key string, f FileDescriptor, binding FileBinding, source io.ReaderAt) (FileStatus, error) {

	if got, e := hashSection(source, 0, f.Bytes); e != nil || got != f.SHA256 {
		return FileStatus{}, errors.New("local file digest mismatch")
	}
	p, e := b.CreateFileTask(ctx, token, key, f, binding)
	if e != nil {
		return FileStatus{}, e
	}
	s, e := b.FileTaskStatus(ctx, token, p.TaskID)
	if e != nil {
		return s, e
	}
	if s.File != f || terminalFileState(s.State) {
		return s, errors.New("task changed or terminal")
	}
	if s.State == "available" || s.State == "verifying" || s.State == "verified" {
		return b.WaitFileAvailable(ctx, token, p)
	}
	var receipt fileReceipt
	if p.Layout.Mode == "single" {
		g, e := b.TaskGrant(ctx, token, p.TaskID, "put-object", "PUT", nil)
		if e != nil {
			return s, e
		}
		e = b.SendGrant(ctx, "PUT", g, f.MediaType, f.Bytes, io.NewSectionReader(source, 0, f.Bytes), &receipt)
		if e != nil {
			return b.recoverUnknown(ctx, token, p, e)
		}
	} else {
		n := int((f.Bytes-1)/p.Layout.PartBytes + 1)
		confirmed := map[int]FilePart{}
		for _, part := range s.Confirmed {
			if part.Number > n {
				return s, errors.New("unexpected confirmed part")
			}
			confirmed[part.Number] = part
		}
		workCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		parts := make(chan int, n)
		for i := 1; i <= n; i++ {
			parts <- i
		}
		close(parts)
		var wg sync.WaitGroup
		var first error
		var mu sync.Mutex
		worker := func() {
			defer wg.Done()
			for num := range parts {
				if workCtx.Err() != nil {
					return
				}
				off := int64(num-1) * p.Layout.PartBytes
				size := min(p.Layout.PartBytes, f.Bytes-off)
				digest, e := hashSection(source, off, size)
				part := FilePart{num, size, digest}
				if e == nil {
					if prior, ok := confirmed[num]; ok {
						if prior != part {
							e = errors.New("local part differs from confirmed progress")
						}
					} else {
						var g FileGrant
						g, e = b.TaskGrant(workCtx, token, p.TaskID, "put-part", "PUT", &part)
						if e == nil {
							var ack FilePart
							e = b.SendGrant(workCtx, "PUT", g, f.MediaType, size, io.NewSectionReader(source, off, size), &ack)
							if e == nil && ack != part {
								e = errors.New("part result mismatch")
							}
						}
					}
				}
				if e != nil {
					mu.Lock()
					if first == nil {
						first = e
						cancel()
					}
					mu.Unlock()
					return
				}
			}
		}
		for i := 0; i < min(3, n); i++ {
			wg.Add(1)
			go worker()
		}
		wg.Wait()
		if first != nil {
			return b.recoverUnknown(ctx, token, p, first)
		}
		if ctx.Err() != nil {
			return s, ctx.Err()
		}
		g, e := b.TaskGrant(ctx, token, p.TaskID, "seal", "POST", nil)
		if e != nil {
			return s, e
		}
		if e = b.SendGrant(ctx, "POST", g, "", 0, nil, &receipt); e != nil {
			return b.recoverUnknown(ctx, token, p, e)
		}
	}
	if receipt.Receipt == "" {
		return s, errors.New("missing verified receipt")
	}
	if _, e = b.ConfirmFileTask(ctx, token, p.TaskID, receipt.Receipt); e != nil {
		return b.recoverUnknown(ctx, token, p, e)
	}
	return b.WaitFileAvailable(ctx, token, p)
}
func (b *Client) recoverUnknown(ctx context.Context, token string, p FilePlan, original error) (FileStatus, error) {
	if ctx.Err() != nil {
		return FileStatus{}, ctx.Err()
	}
	var api *APIError
	if !errors.As(original, &api) || (api.Code != "grant_expired" && api.Code != "gate_unavailable" && api.Code != "files_request_failed") {
		return FileStatus{}, original
	}
	s, e := b.FileTaskStatus(ctx, token, p.TaskID)
	if e == nil && (s.State == "available" || s.State == "verified" || s.State == "verifying") {
		return b.WaitFileAvailable(ctx, token, p)
	}
	return s, original
}
func (b *Client) DownloadReference(ctx context.Context, token string, ref FileReference, output string) error {
	if _, err := b.VerifyFilesIdentity(ctx, token); err != nil {
		return err
	}
	if !ref.valid() || output == "" {
		return errors.New("invalid download reference")
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		return errors.New("output exists")
	}
	// Explicit stable local output sidecar; it is never a stored ticket. A resume
	// is allowed only if its reference metadata matches exactly.
	partial := output + ".starry-partial"
	meta := partial + ".json"
	raw, _ := json.Marshal(ref)
	if st, e := os.Lstat(meta); e == nil && (!st.Mode().IsRegular() || st.Size() > 64<<10) {
		return errors.New("invalid partial metadata")
	}
	if existing, e := os.ReadFile(meta); e == nil {
		if !bytes.Equal(existing, raw) {
			return errors.New("partial download identity mismatch")
		}
	} else if os.IsNotExist(e) {
		m, e := os.OpenFile(meta, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		_, e = m.Write(raw)
		m.Close()
		if e != nil {
			return e
		}
	} else {
		return e
	}
	if i, e := os.Lstat(partial); e == nil && !i.Mode().IsRegular() {
		return errors.New("invalid partial file")
	}
	f, e := os.OpenFile(partial, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() > ref.File.Bytes {
		return errors.New("invalid partial length")
	}
	offset := info.Size()
	if offset < ref.File.Bytes || ref.File.Bytes == 0 {
		g, e := b.ReadGrant(ctx, token, ref, "GET")
		if e != nil {
			return e
		}
		headers := map[string]string{}
		headers["Accept-Encoding"] = "identity"
		if offset > 0 {
			headers["Range"] = fmt.Sprintf("bytes=%d-", offset)
		}
		resp, e := b.fileStream(ctx, "GET", g, "", 0, nil, headers)
		if e != nil {
			return e
		}
		defer resp.Body.Close()
		if (offset == 0 && resp.StatusCode != 200) || (offset > 0 && (resp.StatusCode != 206 || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", offset, ref.File.Bytes-1, ref.File.Bytes))) || resp.ContentLength != ref.File.Bytes-offset {
			return errors.New("download response identity/length mismatch")
		}
		if e := func() error {
			_, e := f.Seek(offset, io.SeekStart)
			if e != nil {
				return e
			}
			n, e := io.CopyN(f, resp.Body, ref.File.Bytes-offset)
			if e != nil || n != ref.File.Bytes-offset {
				return errors.New("incomplete download; retry same output")
			}
			var extra [1]byte
			if n, _ := resp.Body.Read(extra[:]); n != 0 {
				return errors.New("excess download bytes")
			}
			return nil
		}(); e != nil {
			return e
		}
	}
	got, e := hashSection(f, 0, ref.File.Bytes)
	if e != nil || got != ref.File.SHA256 {
		return errors.New("download digest mismatch; retained partial for review")
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = os.Link(partial, output); e != nil {
		return errors.New("cannot publish output without overwrite")
	}
	_ = os.Remove(partial)
	_ = os.Remove(meta)
	return nil
}

// OwnedFileReference returns only an owner-authorized metadata reference. A
// digest alone is not an authority, and no global dedup lookup is exposed.
func (b *Client) OwnedFileReference(ctx context.Context, token string, file FileDescriptor) (FileReference, error) {
	var ref FileReference
	if !file.valid() {
		return ref, errors.New("invalid file identity")
	}
	if _, err := b.VerifyFilesIdentity(ctx, token); err != nil {
		return ref, err
	}
	if err := b.fileControl(ctx, "GET", "files/v1/owned/"+file.SHA256, token, "", nil, &ref); err != nil {
		return ref, err
	}
	if !ref.valid() || ref.File != file || ref.Visibility != "private" || ref.Binding != (FileBinding{"attachment", file.SHA256, file.SHA256}) {
		return ref, errors.New("owner reference mismatch")
	}
	return ref, nil
}
func DecodeFileReference(raw []byte) (FileReference, error) {
	var ref FileReference
	if err := strictFileJSON(bytes.NewReader(raw), &ref); err != nil || !ref.valid() {
		return ref, errors.New("invalid file reference")
	}
	return ref, nil
}
