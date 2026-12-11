package transport

import (
	"errors"
	"net/url"
	"strings"
)

// SearchLanguages sends the explicit filter and the independent ordered preference.
func SearchLanguages(query url.Values, languages, preferred []string) error {
	for _, input := range []struct {
		key    string
		values []string
	}{{"languages", languages}, {"readingLanguages", preferred}} {
		seen := map[string]bool{}
		for _, code := range input.values {
			if seen[code] || code != "zh" && code != "ja" && code != "en" {
				return errors.New(input.key + " must contain distinct zh, ja or en codes")
			}
			seen[code] = true
		}
		if len(input.values) > 0 {
			query.Set(input.key, strings.Join(input.values, ","))
		}
	}
	return nil
}
