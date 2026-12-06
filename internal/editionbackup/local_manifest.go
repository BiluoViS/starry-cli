package editionbackup

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
)

var localKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

type localAddress struct {
	ID       string `json:"resource_id"`
	Revision string `json:"revision"`
}

func (a localAddress) address() Address { return Address{a.ID, a.Revision} }
func (a localAddress) valid() bool {
	return localKey.MatchString(a.ID) && localKey.MatchString(a.Revision)
}

type localBlob struct {
	Hash string `json:"sha256"`
	Size *int64 `json:"size"`
}

func (b localBlob) descriptor() Descriptor { return Descriptor{b.Hash, b.Size} }

func strictJSON(raw []byte, result any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e := d.Decode(result); e != nil {
		return e
	}
	if d.Decode(new(any)) != io.EOF {
		return invalid
	}
	return nil
}

func parseLocal(raw []byte, id string) (graph, error) {
	g := graph{sizes: map[string]int64{}, payloads: map[string][]node{}}
	var m struct {
		Schema string       `json:"schema"`
		Root   localAddress `json:"root"`
		Nodes  []struct {
			Address      localAddress   `json:"address"`
			Kind         string         `json:"resource_type"`
			Format       string         `json:"format"`
			Payload      localBlob      `json:"payload"`
			Dependencies []localAddress `json:"dependencies"`
			Media        []struct {
				localBlob
				Path string  `json:"path"`
				Role *string `json:"role"`
			} `json:"media"`
			Skills []struct {
				localBlob
				Path string `json:"path"`
			} `json:"skill_files"`
		} `json:"nodes"`
		Provenance struct {
			Kind         string          `json:"kind"`
			Revision     *string         `json:"source_graph_revision"`
			Edition      *string         `json:"source_edition_id"`
			Declarations json.RawMessage `json:"declarations"`
			Manifest     *localBlob      `json:"source_manifest"`
			Retained     []localBlob     `json:"retained_manifests"`
		} `json:"provenance"`
	}
	if strictJSON(raw, &m) != nil || m.Schema != "starry.local-manifest.v1" ||
		!m.Root.valid() || len(m.Nodes) == 0 || len(m.Nodes) > 256 {
		return g, invalid
	}
	p := m.Provenance
	switch p.Kind {
	case "device_draft", "adaptation", "personal_backup":
	default:
		return g, invalid
	}
	for _, value := range []*string{p.Revision, p.Edition} {
		if value != nil && !digest.MatchString(*value) {
			return g, invalid
		}
	}
	add := func(blob localBlob, min int64) bool {
		if !blob.descriptor().valid(min) || blob.Hash == id {
			return false
		}
		if old, ok := g.sizes[blob.Hash]; ok {
			return old == *blob.Size
		}
		g.sizes[blob.Hash] = *blob.Size
		g.total += *blob.Size
		return len(g.sizes) <= countLimit && g.total <= MaxDistinctBlobBytes
	}
	provenance := map[string]bool{}
	if p.Manifest != nil {
		if p.Edition == nil || p.Manifest.Hash != *p.Edition ||
			!add(*p.Manifest, 1) || *p.Manifest.Size > manifestLimit {
			return g, invalid
		}
		provenance[p.Manifest.Hash] = true
	}
	if len(p.Retained) > 256 {
		return g, invalid
	}
	for _, blob := range p.Retained {
		if provenance[blob.Hash] || !add(blob, 1) || *blob.Size > manifestLimit {
			return g, invalid
		}
		provenance[blob.Hash] = true
	}
	closure := map[Address][]Address{}
	var payloadBytes int64
	format := m.Nodes[0].Format
	for _, item := range m.Nodes {
		if !item.Address.valid() || !localKey.MatchString(item.Kind) ||
			item.Format != format || (format != "durable" && format != "formal") ||
			!add(item.Payload, 1) || *item.Payload.Size > payloadLimit {
			return g, invalid
		}
		if format == "formal" {
			switch item.Kind {
			case "character", "worldbook", "skill", "collection", "live2d":
			default:
				return g, invalid
			}
		}
		payloadBytes += *item.Payload.Size
		if payloadBytes > payloadLimit || item.Dependencies == nil || item.Media == nil ||
			len(item.Dependencies) > 4096 || len(item.Media) > 4096 || len(item.Skills) > 4096 ||
			(item.Kind == "skill") != (len(item.Skills) > 0) {
			return g, invalid
		}
		n := node{Address: item.Address.address(), Kind: item.Kind,
			Payload: item.Payload.Hash, Size: *item.Payload.Size, format: format}
		if _, dup := closure[n.Address]; dup {
			return g, invalid
		}
		deps := map[Address]bool{}
		for _, dep := range item.Dependencies {
			address := dep.address()
			if !dep.valid() || deps[address] {
				return g, invalid
			}
			deps[address] = true
			n.Dependencies = append(n.Dependencies, address)
		}
		closure[n.Address] = n.Dependencies
		paths := map[string]bool{}
		for _, file := range item.Skills {
			if !logical(file.Path) || paths[file.Path] || !file.descriptor().valid(0) {
				return g, invalid
			}
			paths[file.Path] = true
			n.Skills = append(n.Skills, skillFile{file.descriptor(), file.Path})
		}
		paths = map[string]bool{}
		for _, media := range item.Media {
			if !logical(media.Path) || paths[media.Path] || media.Role == nil || !add(media.localBlob, 1) {
				return g, invalid
			}
			paths[media.Path] = true
		}
		g.payloads[n.Payload] = append(g.payloads[n.Payload], n)
	}
	root := m.Root.address()
	seen := map[Address]bool{root: true}
	queue := []Address{root}
	for i := 0; i < len(queue); i++ {
		deps, ok := closure[queue[i]]
		if !ok {
			return g, invalid
		}
		for _, dep := range deps {
			if !seen[dep] {
				seen[dep] = true
				queue = append(queue, dep)
			}
		}
	}
	if len(seen) != len(m.Nodes) {
		return g, invalid
	}
	g.nodes = len(m.Nodes)
	return g, nil
}
