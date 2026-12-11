// Package editionbackup verifies personal archives of one exact delivery edition.
// It does not implement restore, installation, publication, or authentication.
package editionbackup

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

const manifestLimit = 700 << 10
const payloadLimit = 64 << 20
const blobLimit = 128 << 20

// MaxDistinctBlobBytes is the offline aggregate limit, excluding the manifest.
const MaxDistinctBlobBytes = 512 << 20
const countLimit = 4096
const terms = "4be750cad835d2a437487232d74303eac4e4b49f79d3402abce32d692f3a4883"

var invalid = errors.New("invalid or incomplete fixed edition backup")
var offlineSizeLimit = errors.New("fixed edition backup exceeds the CLI offline size limit")
var digest = regexp.MustCompile(`^[0-9a-f]{64}$`)
var uuid = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func sum(raw []byte) string { d := sha256.Sum256(raw); return hex.EncodeToString(d[:]) }

type Address struct {
	Repository string `json:"source_repository_id"`
	Revision   string `json:"source_revision_id"`
}

func (a Address) valid() bool { return uuid.MatchString(a.Repository) && uuid.MatchString(a.Revision) }

type Descriptor struct {
	Hash string `json:"sha256"`
	Size *int64 `json:"byte_size"`
}

func (d Descriptor) valid(min int64) bool {
	return digest.MatchString(d.Hash) && d.Size != nil && *d.Size >= min && *d.Size <= blobLimit
}

type skillFile struct {
	Descriptor
	Path string `json:"path"`
}
type media struct {
	Descriptor
	Path string  `json:"logical_path"`
	Role *string `json:"reference_role"`
}
type node struct {
	Address
	Kind         string      `json:"resource_type"`
	Source       string      `json:"source_manifest_digest"`
	TermsVersion string      `json:"terms_version"`
	TermsDigest  string      `json:"terms_digest"`
	Payload      string      `json:"payload_digest"`
	Size         int64       `json:"payload_byte_size"`
	Dependencies []Address   `json:"dependencies"`
	Media        []media     `json:"media"`
	Skills       []skillFile `json:"skill_files"`
	format       string
}
type graph struct {
	sizes    map[string]int64
	payloads map[string][]node
	nodes    int
	total    int64
}

func logical(s string) bool {
	if len(s) == 0 || len(s) > 1024 || strings.ContainsAny(s, `\:`) || strings.IndexFunc(s, func(r rune) bool { return r < 32 }) >= 0 {
		return false
	}
	for _, part := range strings.Split(s, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}
func parse(raw []byte, id string) (graph, error) {
	g, err := parseManifest(raw, id)
	if g.total > MaxDistinctBlobBytes {
		return g, offlineSizeLimit
	}
	return g, err
}

func parseManifest(raw []byte, id string) (graph, error) {
	g := graph{sizes: map[string]int64{}, payloads: map[string][]node{}}
	if len(raw) > manifestLimit || !digest.MatchString(id) || sum(raw) != id || !utf8.Valid(raw) {
		return g, invalid
	}
	var header struct {
		Schema string `json:"schema"`
	}
	if json.Unmarshal(raw, &header) != nil {
		return g, invalid
	}
	if header.Schema == "starry.local-manifest.v1" {
		return parseLocal(raw, id)
	}
	var m struct {
		Schema     string `json:"schema"`
		Repository string `json:"root_repository_id"`
		Revision   string `json:"root_revision_id"`
		Nodes      []node `json:"nodes"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&m) != nil || dec.Decode(new(any)) != io.EOF || m.Schema != "starry.delivery-manifest.v1" || len(m.Nodes) == 0 || len(m.Nodes) > 256 {
		return g, invalid
	}
	add := func(h string, n int64) bool {
		if h == id {
			return false
		}
		if old, ok := g.sizes[h]; ok {
			return old == n
		}
		g.sizes[h] = n
		g.total += n
		return len(g.sizes) <= countLimit && g.total <= MaxDistinctBlobBytes
	}
	closure := map[Address][]Address{}
	var payloadBytes int64
	for _, n := range m.Nodes {
		if !n.valid() || n.TermsVersion != "local-copy-v1" || n.TermsDigest != terms || len(n.Source) != 71 || !strings.HasPrefix(n.Source, "sha256:") || !digest.MatchString(n.Source[7:]) || !digest.MatchString(n.Payload) || n.Size < 1 || n.Size > payloadLimit {
			return g, invalid
		}
		switch n.Kind {
		case "character", "worldbook", "skill", "collection", "live2d":
		default:
			return g, invalid
		}
		payloadBytes += n.Size
		if payloadBytes > payloadLimit || !add(n.Payload, n.Size) {
			return g, invalid
		}
		if _, ok := closure[n.Address]; ok {
			return g, invalid
		}
		if n.Dependencies == nil || n.Media == nil || len(n.Dependencies) > 4096 || len(n.Media) > 4096 || len(n.Skills) > 4096 || (n.Kind == "skill") != (len(n.Skills) > 0) {
			return g, invalid
		}
		closure[n.Address] = n.Dependencies
		g.payloads[n.Payload] = append(g.payloads[n.Payload], n)
		deps := map[Address]bool{}
		for _, v := range n.Dependencies {
			if !v.valid() || deps[v] {
				return g, invalid
			}
			deps[v] = true
		}
		paths := map[string]bool{}
		for _, v := range n.Skills {
			if !v.valid(0) || !logical(v.Path) || paths[v.Path] {
				return g, invalid
			}
			paths[v.Path] = true
		}
		for _, v := range n.Media {
			if !v.valid(1) || !logical(v.Path) || v.Role == nil || !add(v.Hash, *v.Size) {
				return g, invalid
			}
		}
	}
	root := Address{m.Repository, m.Revision}
	seen := map[Address]bool{root: true}
	queue := []Address{root}
	for i := 0; i < len(queue); i++ {
		ds, ok := closure[queue[i]]
		if !ok {
			return g, invalid
		}
		for _, d := range ds {
			if !seen[d] {
				seen[d] = true
				queue = append(queue, d)
			}
		}
	}
	if len(seen) != len(m.Nodes) {
		return g, invalid
	}
	g.nodes = len(m.Nodes)
	return g, nil
}
func (n node) checkPayload(raw []byte) error {
	var d struct {
		Kind    string          `json:"asset_type"`
		Schema  string          `json:"schema_version"`
		Content json.RawMessage `json:"content"`
	}
	if n.format == "durable" {
		var durable struct {
			Kind        string          `json:"resource_type"`
			Schema      *int            `json:"schema_version"`
			Data        json.RawMessage `json:"data"`
			Attribution json.RawMessage `json:"asset_attribution"`
			Pinned      json.RawMessage `json:"pinned_worldbook"`
		}
		if !utf8.Valid(raw) || strictJSON(raw, &durable) != nil ||
			durable.Kind != n.Kind || durable.Schema == nil || *durable.Schema != 1 ||
			len(durable.Data) == 0 || durable.Data[0] != '{' {
			return invalid
		}
		var identity struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(durable.Data, &identity) != nil || identity.ID != n.Repository {
			return invalid
		}
		d.Content = durable.Data
	} else {
		if !utf8.Valid(raw) || json.Unmarshal(raw, &d) != nil || d.Kind != n.Kind || d.Schema != "starry_formal_asset_manifest_v1" || len(d.Content) == 0 || d.Content[0] != '{' {
			return invalid
		}
	}
	if n.Kind != "skill" {
		return nil
	}
	var c struct {
		Files []struct {
			Path    string  `json:"path"`
			Content *string `json:"content"`
		} `json:"files"`
	}
	if json.Unmarshal(d.Content, &c) != nil || len(c.Files) != len(n.Skills) {
		return invalid
	}
	expected := map[string]Descriptor{}
	for _, f := range n.Skills {
		expected[f.Path] = f.Descriptor
	}
	for _, f := range c.Files {
		e, ok := expected[f.Path]
		if !ok || f.Content == nil || len(*f.Content) != base64.StdEncoding.EncodedLen(int(*e.Size)) {
			return invalid
		}
		b, err := base64.StdEncoding.Strict().DecodeString(*f.Content)
		if err != nil || int64(len(b)) != *e.Size || sum(b) != e.Hash {
			return invalid
		}
		delete(expected, f.Path)
	}
	return nil
}
