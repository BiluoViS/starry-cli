package transport

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strconv"
	"unicode/utf8"
)

func DecodeInput(data json.RawMessage, out any) error {
	return DecodeInputBounded(data, out, 64<<10)
}

func DecodeInputBounded(data json.RawMessage, out any, limit int) error {
	if len(data) == 0 {
		data = json.RawMessage(`{}`)
	}
	if len(data) > limit || len(bytes.TrimSpace(data)) == 0 || bytes.TrimSpace(data)[0] != '{' {
		return errors.New("invalid JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	if decoder.Decode(out) != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid command input")
	}
	return nil
}

func PageQuery(limit *int, maximum int, cursor string, bodyLimit *int) (url.Values, error) {
	if limit != nil && (*limit < 1 || *limit > maximum) {
		return nil, errors.New("invalid limit")
	}
	if bodyLimit != nil && (*bodyLimit < 1000 || *bodyLimit > 12000) {
		return nil, errors.New("invalid bodyLimit")
	}
	if len(cursor) > 8192 {
		return nil, errors.New("invalid cursor")
	}
	for _, ch := range cursor {
		if ch < 33 || ch > 126 {
			return nil, errors.New("invalid cursor")
		}
	}
	q := url.Values{}
	if limit != nil {
		q.Set("limit", strconv.Itoa(*limit))
	}
	if bodyLimit != nil {
		q.Set("bodyLimit", strconv.Itoa(*bodyLimit))
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	return q, nil
}

func ValidText(value string, maximum int) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= maximum
}

// ReadingObjectResult preserves the original object for responses that do not
// use standard reading pagination, including ranked search.
func ReadingObjectResult(raw json.RawMessage, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	if !validReadingObject(raw) {
		return nil, NewAPIError(503, "upstream_unavailable")
	}
	return map[string]any{"data": raw}, nil
}

func validReadingObject(raw json.RawMessage) bool {
	return len(raw) <= 1<<20 && bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) && json.Valid(raw)
}

// ReadingPageCursor validates standard reading pagination. An empty cursor
// means the server explicitly confirmed completion, never an absent page.
func ReadingPageCursor(raw json.RawMessage) (string, error) {
	if !validReadingObject(raw) {
		return "", NewAPIError(503, "upstream_unavailable")
	}
	var value struct {
		Page *struct {
			HasMore    *bool   `json:"hasMore"`
			NextCursor *string `json:"nextCursor"`
			EndReason  string  `json:"endReason"`
		} `json:"page"`
	}
	if json.Unmarshal(raw, &value) != nil || value.Page == nil || value.Page.HasMore == nil || value.Page.NextCursor == nil {
		return "", NewAPIError(503, "invalid_page")
	}
	page := value.Page
	if *page.HasMore {
		if *page.NextCursor != "" && page.EndReason == "limit" {
			return *page.NextCursor, nil
		}
	} else if *page.NextCursor == "" && page.EndReason == "complete" {
		return "", nil
	}
	return "", NewAPIError(503, "invalid_page")
}

func ReadingResult(raw json.RawMessage, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	if _, err := ReadingPageCursor(raw); err != nil {
		return nil, err
	}
	return map[string]any{"data": raw}, nil
}
