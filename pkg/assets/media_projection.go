package assets

import (
	"errors"
	"regexp"
	"strings"
)

var canonicalAssetUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// ParseCanonicalAssetURI parses canonical asset://<uuid> references and returns
// the normalized lowercase UUID.
func ParseCanonicalAssetURI(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) <= len("asset://") || !strings.EqualFold(trimmed[:len("asset://")], "asset://") {
		return "", false
	}
	id := strings.ToLower(trimmed[len("asset://"):])
	if !canonicalAssetUUIDPattern.MatchString(id) {
		return "", false
	}
	return id, true
}

// MediaOccurrenceSpec represents a single spec projection under the M0 v4.1
// four-tuple (revision_id, document_key, occurrence_key, spec).
type MediaOccurrenceSpec struct {
	Spec          string `json:"spec"`
	Visibility    string `json:"visibility"`
	MIME          string `json:"mime"`
	SHA256        string `json:"sha256"`
	ByteSize      int64  `json:"byte_size"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	URL           string `json:"url,omitempty"`
	PublicationID string `json:"publication_id,omitempty"`
	FileRef       string `json:"file_ref,omitempty"`
	RequiresGrant bool   `json:"requires_grant,omitempty"`
}

// Validate enforces strict url vs file_ref mutual exclusion.
func (s MediaOccurrenceSpec) Validate() error {
	switch s.Visibility {
	case "public":
		if strings.TrimSpace(s.URL) == "" {
			return errors.New("public media spec requires url")
		}
		if strings.TrimSpace(s.FileRef) != "" || s.RequiresGrant {
			return errors.New("public media spec must not carry file_ref or requires_grant")
		}
	case "private":
		if strings.TrimSpace(s.FileRef) == "" || !s.RequiresGrant {
			return errors.New("private media spec requires file_ref and requires_grant=true")
		}
		if strings.TrimSpace(s.URL) != "" || strings.TrimSpace(s.PublicationID) != "" {
			return errors.New("private media spec must not carry public url or publication_id")
		}
	default:
		return errors.New("unsupported media spec visibility")
	}
	return nil
}

// MediaOccurrenceProjection represents one read-time projection row keyed by
// (revision_id, document_key, occurrence_key).
type MediaOccurrenceProjection struct {
	RevisionID    string                         `json:"revision_id"`
	DocumentKey   string                         `json:"document_key"`
	OccurrenceKey string                         `json:"occurrence_key"`
	Visible       bool                           `json:"visible"`
	EntryID       string                         `json:"entry_id,omitempty"`
	Position      *int                           `json:"position,omitempty"`
	Specs         map[string]MediaOccurrenceSpec `json:"specs"`
}

// Validate checks M0 v4.1 invariants on a single occurrence projection.
func (p MediaOccurrenceProjection) Validate() error {
	if strings.TrimSpace(p.RevisionID) == "" || strings.TrimSpace(p.DocumentKey) == "" || strings.TrimSpace(p.OccurrenceKey) == "" {
		return errors.New("revision_id, document_key, and occurrence_key are required")
	}
	hasEntry := strings.TrimSpace(p.EntryID) != ""
	hasPos := p.Position != nil
	if hasEntry != hasPos {
		return errors.New("entry_id and position must be both set or both omitted")
	}
	if !p.Visible && len(p.Specs) > 0 {
		return errors.New("invisible media occurrence must not expose specs")
	}
	for _, spec := range p.Specs {
		if err := spec.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// CompositeKey returns document_key::occurrence_key to keep multi-file Skill
// occurrences (e.g. SKILL.md:md:0 vs references/guide.md:md:0) collision-free.
func (p MediaOccurrenceProjection) CompositeKey() string {
	return p.DocumentKey + "::" + p.OccurrenceKey
}
