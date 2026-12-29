package assets

import "testing"

func TestMediaOccurrenceProjectionContract(t *testing.T) {
	id, ok := ParseCanonicalAssetURI("ASSET://11111111-1111-4111-8111-111111111111")
	if !ok || id != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("unexpected ParseCanonicalAssetURI result: %q, %v", id, ok)
	}
	if _, ok := ParseCanonicalAssetURI("/api/v1/starry/assets/bad/media/main"); ok {
		t.Fatal("expected legacy path to be rejected")
	}

	// M0-FIX-02: multi-file md:0 non-collision
	skillEntry := MediaOccurrenceProjection{
		RevisionID:    "rev-1",
		DocumentKey:   "SKILL.md",
		OccurrenceKey: "md:0",
		Visible:       true,
		Specs: map[string]MediaOccurrenceSpec{
			"tile640": {
				Spec:          "tile640",
				Visibility:    "public",
				MIME:          "image/webp",
				URL:           "https://cdn.example.test/pub/1",
				PublicationID: "pub-1",
			},
		},
	}
	guideEntry := MediaOccurrenceProjection{
		RevisionID:    "rev-1",
		DocumentKey:   "references/guide.md",
		OccurrenceKey: "md:0",
		Visible:       true,
		Specs: map[string]MediaOccurrenceSpec{
			"main": {
				Spec:          "main",
				Visibility:    "private",
				MIME:          "image/png",
				FileRef:       "files://obj/2",
				RequiresGrant: true,
			},
		},
	}
	if err := skillEntry.Validate(); err != nil {
		t.Fatalf("skillEntry validate failed: %v", err)
	}
	if err := guideEntry.Validate(); err != nil {
		t.Fatalf("guideEntry validate failed: %v", err)
	}
	if skillEntry.CompositeKey() == guideEntry.CompositeKey() {
		t.Fatal("multi-file md:0 keys collided")
	}

	// Mutual exclusion: public spec with file_ref must fail
	bad := MediaOccurrenceSpec{
		Spec:       "tile640",
		Visibility: "public",
		URL:        "https://cdn.example.test/pub/1",
		FileRef:    "files://illegal",
	}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected public spec with file_ref to fail validation")
	}

	// Invisible occurrence with specs must fail
	inv := MediaOccurrenceProjection{
		RevisionID:    "rev-1",
		DocumentKey:   "references/guide.md",
		OccurrenceKey: "md:1",
		Visible:       false,
		Specs:         skillEntry.Specs,
	}
	if err := inv.Validate(); err == nil {
		t.Fatal("expected invisible occurrence with specs to fail validation")
	}
}
