package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

// Local archive Graph is the only boundary allowed to decode its historical
// Base64 member bytes. Remote tools accept immutable file references only.
func transferSkillMembers(ctx context.Context, client *transport.Client, token, key string, value any, hydrateDir string) error {
	switch v := value.(type) {
	case map[string]any:
		for k, child := range v {
			if k != "files" {
				if e := transferSkillMembers(ctx, client, token, key, child, hydrateDir); e != nil {
					return e
				}
				continue
			}
			items, ok := child.([]any)
			if !ok {
				return errors.New("invalid Skill file inventory")
			}
			seen := map[string]bool{}
			for i, item := range items {
				m, ok := item.(map[string]any)
				if !ok {
					return errors.New("invalid Skill member")
				}
				path, _ := m["path"].(string)
				mime, _ := m["media_type"].(string)
				if path == "" || len(path) > 2048 || strings.ContainsAny(path, `\:%`+"\x00") || seen[path] {
					return errors.New("invalid Skill member path")
				}
				for _, part := range strings.Split(path, "/") {
					if part == "" || part == "." || part == ".." {
						return errors.New("invalid Skill member path")
					}
				}
				seen[path] = true
				if hydrateDir != "" {
					raw, _ := json.Marshal(m["reference"])
					ref, e := transport.DecodeFileReference(raw)
					if e != nil || ref.File.MediaType != mime || ref.Visibility != "private" || ref.File.Bytes > 4<<20 {
						return errors.New("invalid Skill member reference")
					}
					if ref.RelativePath != "" && ref.RelativePath != path {
						return errors.New("Skill member path changed")
					}
					target := filepath.Join(hydrateDir, stableID(path+ref.File.SHA256+ref.File.Revision))
					if st, err := os.Lstat(target); err == nil {
						if !st.Mode().IsRegular() || st.Size() != ref.File.Bytes {
							return errors.New("cached Skill member mismatch")
						}
					} else if os.IsNotExist(err) {
						if e = client.DownloadReference(ctx, token, ref, target); e != nil {
							return e
						}
					} else {
						return err
					}
					data, e := os.ReadFile(target)
					if e != nil || int64(len(data)) != ref.File.Bytes || fmt.Sprintf("%x", sha256.Sum256(data)) != ref.File.SHA256 {
						return errors.New("cached Skill member digest mismatch")
					}
					items[i] = map[string]any{"path": path, "media_type": mime, "content": base64.StdEncoding.EncodeToString(data)}
					continue
				}
				if existing, ok := m["reference"]; ok {
					raw, _ := json.Marshal(existing)
					ref, e := transport.DecodeFileReference(raw)
					if e != nil || ref.Visibility != "private" || ref.File.MediaType != mime {
						return errors.New("invalid retained member reference")
					}
					continue
				}
				encoded, ok := m["content"].(string)
				if !ok || len(encoded) > base64.StdEncoding.EncodedLen(4<<20) {
					return errors.New("local member content missing or too large")
				}
				data, e := base64.StdEncoding.Strict().DecodeString(encoded)
				if e != nil {
					return errors.New("invalid local Skill member encoding")
				}
				h := sha256.Sum256(data)
				digest := hex.EncodeToString(h[:])
				file := transport.FileDescriptor{ResourceID: digest, Revision: digest, SHA256: digest, Bytes: int64(len(data)), MediaType: mime}
				binding := transport.FileBinding{Kind: "attachment", TargetID: digest, Revision: digest}
				// Recreate the same task across process restart; no receipt or signed URL
				// is persisted in package/progress metadata.
				if _, e = client.UploadFileV1(ctx, token, stableID(key+"\x00"+path+"\x00"+digest), file, binding, bytes.NewReader(data)); e != nil {
					return e
				}
				ref, e := client.OwnedFileReference(ctx, token, file)
				if e != nil {
					return e
				}
				items[i] = map[string]any{"path": path, "media_type": mime, "reference": ref}
			}
		}
	case []any:
		for _, child := range v {
			if e := transferSkillMembers(ctx, client, token, key, child, hydrateDir); e != nil {
				return e
			}
		}
	}
	return nil
}
