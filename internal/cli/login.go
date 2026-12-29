package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/community"
)

type loginOptions struct {
	NoBrowser bool
	QRFile    string
	AuthJSON  bool
	PollTick  func(time.Duration) <-chan time.Time
}

func openBrowser(ctx context.Context, target string) error {
	var command string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		command, args = "open", []string{target}
	case "windows":
		command, args = "rundll32", []string{"url.dll,FileProtocolHandler", target}
	default:
		command, args = "xdg-open", []string{target}
	}
	openCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return exec.CommandContext(openCtx, command, args...).Run()
}

func login(ctx context.Context, client *community.Client, browser func(context.Context, string) error, stderr io.Writer, proposal *community.AIIdentityProposal, opts loginOptions) (community.OAuthMetadata, community.OAuthTokens, error) {
	metadata, err := client.DiscoverOAuth(ctx)
	if err != nil {
		return metadata, community.OAuthTokens{}, err
	}
	device, err := client.StartDeviceAuthorization(ctx, community.AgentScopes, metadata.Resource, proposal)
	if err != nil {
		return metadata, community.OAuthTokens{}, err
	}
	if opts.QRFile != "" {
		if err := writeQRPNG(opts.QRFile, device.VerificationURIComplete); err != nil {
			return metadata, community.OAuthTokens{}, err
		}
	}
	if opts.AuthJSON {
		payload := map[string]any{
			"event":                     "device_authorization",
			"verification_uri":          device.VerificationURI,
			"verification_uri_complete": device.VerificationURIComplete,
			"user_code":                 device.UserCode,
			"expires_in":                device.ExpiresIn,
			"interval":                  device.Interval,
		}
		if opts.QRFile != "" {
			payload["qr_file"] = opts.QRFile
		}
		_ = json.NewEncoder(stderr).Encode(payload)
	} else {
		if qr, err := renderTerminalQR(device.VerificationURIComplete); err == nil {
			fmt.Fprint(stderr, qr)
		}
		fmt.Fprintf(stderr, "Verification code: %s\n", device.UserCode)
		fmt.Fprintf(stderr, "Open this URL on any device to authorize Starry CLI:\n%s\n", device.VerificationURIComplete)
		fmt.Fprintf(stderr, "Or visit %s and enter code: %s\n", device.VerificationURI, device.UserCode)
		if opts.QRFile != "" {
			fmt.Fprintf(stderr, "QR code saved to: %s\n", opts.QRFile)
		}
	}
	if !opts.NoBrowser && browser != nil {
		_ = browser(ctx, device.VerificationURIComplete)
	}
	tick := opts.PollTick
	if tick == nil {
		tick = time.After
	}
	interval := time.Duration(device.Interval) * time.Second
	if interval < time.Second {
		interval = 5 * time.Second
	}
	deadline := time.Now().Add(time.Duration(device.ExpiresIn) * time.Second)
	for {
		if time.Now().After(deadline) {
			return metadata, community.OAuthTokens{}, errors.New("authorization expired; run login again")
		}
		select {
		case <-ctx.Done():
			return metadata, community.OAuthTokens{}, errors.New("authorization timed out or cancelled; run login again")
		case <-tick(interval):
		}
		tokens, err := client.PollDeviceToken(ctx, device.DeviceCode, metadata.Resource)
		if err == nil {
			return metadata, tokens, nil
		}
		var apiErr *community.APIError
		if errors.As(err, &apiErr) {
			switch apiErr.Code {
			case "oauth.authorization_pending":
				continue
			case "oauth.slow_down":
				interval += 5 * time.Second
				continue
			case "oauth.access_denied":
				return metadata, community.OAuthTokens{}, errors.New("authorization denied; run login to try again")
			case "oauth.expired_token":
				return metadata, community.OAuthTokens{}, errors.New("authorization expired; run login again")
			}
		}
		return metadata, community.OAuthTokens{}, err
	}
}

func runLogin(ctx context.Context, path string, timeout time.Duration, stdout, stderr io.Writer, proposal *community.AIIdentityProposal, opts loginOptions) int {
	return runLoginWithBrowser(ctx, path, timeout, stdout, stderr, openBrowser, proposal, opts)
}

func runLoginWithBrowser(ctx context.Context, path string, timeout time.Duration, stdout, stderr io.Writer, browser func(context.Context, string) error, proposal *community.AIIdentityProposal, opts loginOptions) int {
	if os.Getenv("STARRY_API_KEY") != "" {
		return report(stderr, errors.New("unset STARRY_API_KEY before browser login"))
	}
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	if timeout > 10*time.Minute {
		return report(stderr, errors.New("login timeout must not exceed 10 minutes"))
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	lock, err := lockConfig(ctx, path)
	if err != nil {
		return report(stderr, err)
	}
	defer closeConfigLock(lock)
	var cfg config
	if _, err := os.Lstat(path); err == nil {
		cfg, err = readConfig(path)
		if err != nil {
			return report(stderr, err)
		}
	} else if !os.IsNotExist(err) {
		return report(stderr, errors.New("cannot read credential config"))
	}
	if retiredEndpointEnv() {
		return report(stderr, errors.New("retired endpoint variables; update explicit deployment configuration"))
	}
	configureEndpoints(&cfg)
	client, err := community.NewClient(transportConfig(cfg))
	if err != nil {
		return report(stderr, err)
	}
	metadata, tokens, err := login(ctx, client, browser, stderr, proposal, opts)
	if err != nil {
		return report(stderr, err)
	}
	cfg.BackendURL, cfg.OAuthIssuer, cfg.Resource = client.BackendURL(), metadata.Issuer, metadata.Resource
	storeTokens(&cfg, tokens)
	if err := saveConfig(path, cfg); err != nil {
		return report(stderr, err)
	}
	auth, err := client.VerifyAccess(ctx, tokens.AccessToken, metadata.Issuer, metadata.Resource)
	if err != nil {
		return report(stderr, err)
	}
	if err := json.NewEncoder(stdout).Encode(map[string]any{"data": auth.Principal, "loggedIn": true}); err != nil {
		return report(stderr, errors.New("cannot write output"))
	}
	return 0
}
