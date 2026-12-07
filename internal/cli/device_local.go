package cli

import "github.com/allenvissong-source/starry-cli/pkg/transport"

func deviceFailure(code, message string) error {
	return &transport.APIError{Status: 400, Code: code, Message: message}
}
