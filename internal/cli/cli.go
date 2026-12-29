package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/actions"
	"github.com/allenvissong-source/starry-cli/pkg/assets"
	"github.com/allenvissong-source/starry-cli/pkg/community"
)

const help = `Starry CLI — 直接连接后端，无需 MCP 服务
用法: starry-cli COMMAND [--input FILE|-] [--config FILE]
命令: --version login logout whoami identity [list|create|update]
      list search topics post comments stats notifications inbox
      create-dynamic create-article create-comment operation
      asset search|get|package|revisions|lineage|diff
      character list|get|create|update|delete|bindings|bind|unbind|media set
      worldbook list|get|create|update|delete|entries list|get|create|update|delete|apply|media set
      skill list|get|create|update|delete
      resource use-access — 每次使用前核验来源与依赖权限
      resource edit-access — 保存或另存前核验当前编辑许可
      character skills list|bind|update|unbind|apply
      collection list|get|create|update|delete; collection items list|apply
      asset operation
      asset preview|publish|policy
      asset acquire-plan|acquire|update-source|fork|stats|notifications|inbox
      asset acquire-plan / acquire：显式 mode=durable 获取完整固定版本至账号库，不传 selection
      asset publish：仅正式发布可传 deliveryTermsVersion=local-copy-v1；省略不表示同意
      asset delivery-fact：按 type、requestKey 查询本账号云端交付事实，不表示本机已安装，不提供下载地址
      device host-start|host-status|pair|list|manifest|blob|install：本机服务、显式配对和固定版本管理，详见 device --help
      asset suggestions list|get|create|withdraw|reject|adopt
      asset comments list|create
      media upload|download|operation
      character import|export; worldbook import|export; skill import|export; collection import|export
      watch [--domain community|assets] [--cursor-file FILE] [--once] [--timeout DURATION] [--dispatch]
      watch-state --state-file FILE [--input FILE|-]
生产默认: API https://api.dustarry.com；网页 https://dustarry.com；直传 https://files.dustarry.com/
配置: STARRY_API_BASE, STARRY_API_KEY, STARRY_WEB_BASE, STARRY_MEDIA_BASE, STARRY_FILES_BASE, STARRY_ACCESS_REGION
      或 STARRY_CLI_CONFIG 指向 0600 JSON 配置；默认用户配置目录/starry-cli/config.json
输入: 一个 JSON 对象，最多 64 KiB；Skill 与绑定写入最多 4 MiB；省略 --input 时使用 {}
login [--no-browser] [--qr-file FILE] [--auth-json] [--input FILE|-]: 设备码/二维码跨设备授权登录，可提前提交 AI 草稿
输出: JSON；watch 输出 NDJSON，收到 inbox_updated 后刷新 notifications
发布必须明确 publishAs 和 requestKey；未知结果保留原 key 和完整 payload。
`

type config struct {
	BackendURL       string         `json:"backendUrl"`
	APIKey           string         `json:"apiKey"`
	PublicWebURL     string         `json:"publicWebUrl"`
	FilesBase        string         `json:"filesBase,omitempty"`
	MediaBase        string         `json:"mediaBase,omitempty"`
	Environment      string         `json:"environment,omitempty"`
	DeploymentID     string         `json:"deploymentId,omitempty"`
	DataRealmID      string         `json:"dataRealmId,omitempty"`
	EntranceID       string         `json:"entranceId,omitempty"`
	Handler          *handlerConfig `json:"handler,omitempty"`
	OAuthIssuer      string         `json:"oauthIssuer,omitempty"`
	Resource         string         `json:"resource,omitempty"`
	AccessToken      string         `json:"accessToken,omitempty"`
	AccessExpiry     time.Time      `json:"accessExpiresAt,omitempty"`
	RefreshUncertain bool           `json:"refreshUncertain,omitempty"`
}

func readBounded(reader io.Reader, max int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, max+1))
	if err != nil || int64(len(data)) > max {
		return nil, errors.New("input exceeds limit or cannot be read")
	}
	return data, nil
}

var errCredentialPrivacy = errors.New("credential config requires mode 0600 or a private Windows ACL")

func readFile(path string, max int64, private bool) ([]byte, error) {
	// State files, task cursors and progress files keep their existing
	// platform policy. Credentials always use a file-handle check below.
	if private && runtime.GOOS != "windows" {
		return readCheckedFile(path, max, credentialFilePrivate)
	}
	return readCheckedFile(path, max, nil)
}

func readCheckedFile(path string, max int64, private func(*os.File, os.FileInfo) bool) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open input file")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("input must be a regular file")
	}
	if private != nil && !private(file, info) {
		return nil, errCredentialPrivacy
	}
	return readBounded(file, max)
}

func readConfig(path string) (config, error) {
	var cfg config
	if path != "" {
		raw, err := readCheckedFile(path, 16<<10, credentialFilePrivate)
		if err != nil {
			return cfg, err
		}
		if err := community.DecodeInput(raw, &cfg); err != nil {
			return cfg, errors.New("invalid credential config")
		}
	}
	return cfg, nil
}

func loadConfig(path string) (config, error) {
	cfg, err := readConfig(path)
	if err != nil {
		return cfg, err
	}
	oldBackend := cfg.BackendURL
	if retiredEndpointEnv() {
		return cfg, errors.New("retired endpoint variables; use STARRY_API_BASE, STARRY_WEB_BASE and STARRY_FILES_BASE")
	}
	configureEndpoints(&cfg)
	if cfg.APIKey != "" && oldBackend != "" && os.Getenv("STARRY_API_KEY") == "" && strings.TrimSuffix(strings.TrimRight(oldBackend, "/"), "/api") != strings.TrimSuffix(strings.TrimRight(cfg.BackendURL, "/"), "/api") {
		return cfg, errors.New("credential issuer changed; explicitly sign in on the new entrance")
	}
	if value := os.Getenv("STARRY_API_KEY"); value != "" {
		cfg.APIKey = value
	}
	if !validCredential(cfg.APIKey) {
		return cfg, errors.New("run login or set a manual credential in private config")
	}
	if strings.HasPrefix(cfg.APIKey, "stro_") && (os.Getenv("STARRY_API_KEY") != "" || path == "") {
		return cfg, errors.New("OAuth refresh requires a writable private config; unset STARRY_API_KEY")
	}
	return cfg, nil
}

func retiredEndpointEnv() bool {
	return os.Getenv("STARRY_BACKEND_URL") != "" || os.Getenv("STARRY_PUBLIC_WEB_URL") != "" || os.Getenv("STARRY_CAS_DIRECT_UPLOAD_ORIGIN") != ""
}
func configureEndpoints(cfg *config) {
	if retiredEndpointEnv() {
		cfg.BackendURL = ""
		cfg.EntranceID = "invalid-retired-configuration"
		return
	}
	for key, field := range map[string]*string{
		"STARRY_API_BASE":      &cfg.BackendURL,
		"STARRY_WEB_BASE":      &cfg.PublicWebURL,
		"STARRY_FILES_BASE":    &cfg.FilesBase,
		"STARRY_MEDIA_BASE":    &cfg.MediaBase,
		"STARRY_ENVIRONMENT":   &cfg.Environment,
		"STARRY_DEPLOYMENT_ID": &cfg.DeploymentID,
		"STARRY_DATA_REALM_ID": &cfg.DataRealmID,
		"STARRY_ACCESS_REGION": &cfg.EntranceID,
	} {
		if value := os.Getenv(key); value != "" {
			*field = value
		}
	}
	if cfg.Environment != "" && cfg.DeploymentID != "" && !strings.Contains(cfg.DeploymentID, ":") {
		cfg.DeploymentID = cfg.Environment + ":" + cfg.DeploymentID
	}
	if cfg.BackendURL == "" && cfg.Environment == "" && cfg.DeploymentID == "" && cfg.DataRealmID == "" && cfg.PublicWebURL == "" && cfg.FilesBase == "" && cfg.MediaBase == "" {
		switch cfg.EntranceID {
		case "global":
			cfg.BackendURL = "https://api.dustarry.com/api/"
		case "cn":
			cfg.BackendURL = "https://api.dustarry.cn/api/"
		}
	}
	if cfg.EntranceID == "local" {
		cfg.EntranceID = "custom"
	}
}

func transportConfig(cfg config) community.Config {
	return community.Config{BackendURL: cfg.BackendURL, PublicWebURL: cfg.PublicWebURL, FilesBase: cfg.FilesBase, MediaBase: cfg.MediaBase, Environment: cfg.Environment, DeploymentID: cfg.DeploymentID, DataRealmID: cfg.DataRealmID, EntranceID: cfg.EntranceID}
}
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "version") {
		if err := json.NewEncoder(stdout).Encode(map[string]any{"data": versionInfo()}); err != nil {
			return report(stderr, errors.New("cannot write version"))
		}
		return 0
	}
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" || args[0] == "-h" {
		fmt.Fprint(stdout, help)
		return 0
	}
	command := args[0]
	if command == "device" {
		return runDevice(ctx, args[1:], stdout, stderr)
	}
	resourceName := ""
	if command == "asset" || command == "character" || command == "worldbook" || command == "skill" || command == "collection" || command == "media" || command == "resource" {
		parts := []string{command}
		index := 1
		for index < len(args) && !strings.HasPrefix(args[index], "-") {
			parts = append(parts, args[index])
			index++
		}
		resourceCommand := strings.Join(parts, " ")
		if definition, ok := actions.Command(resourceCommand); ok {
			resourceName = definition.Name
		} else {
			resourceName = map[string]string{
				"media upload": "local_media_upload", "media download": "local_media_download", "asset delivery-download": "local_delivery_download",
				"character import": "local_character_import", "character export": "local_character_export",
				"worldbook import": "local_worldbook_import", "worldbook export": "local_worldbook_export",
				"skill import": "local_skill_import", "skill export": "local_skill_export",
				"collection import": "local_collection_import", "collection export": "local_collection_export",
			}[resourceCommand]
		}
		if resourceName == "" {
			return report(stderr, errors.New("unknown resource action; use --help"))
		}
		args = append([]string{command}, args[index:]...)
	}
	identityAction := ""
	if command == "identity" && len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		identityAction = args[1]
		args = append([]string{command}, args[2:]...)
	}
	definition, ok := actions.Command(command)
	name := definition.Name
	if resourceName != "" {
		name, ok = resourceName, true
	}
	if identityAction != "" {
		definition, ok = actions.Command("identity " + identityAction)
		name = definition.Name
		if !ok {
			return report(stderr, errors.New("unknown identity action"))
		}
	}
	if !ok && command != "watch" && command != "watch-state" && command != "login" && command != "logout" && command != "whoami" {
		return report(stderr, errors.New("unknown command; use --help"))
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	input := flags.String("input", "", "JSON file or -")
	configPath := flags.String("config", os.Getenv("STARRY_CLI_CONFIG"), "private config")
	cursorPath := flags.String("cursor-file", "", "persistent inbox revision")
	once := flags.Bool("once", false, "stop after one update")
	timeout := flags.Duration("timeout", 0, "watch duration")
	dispatch := flags.Bool("dispatch", false, "dispatch notifications to configured host")
	domain := flags.String("domain", "", "community or assets inbox")
	statePath := flags.String("state-file", "", "private local dispatch state")
	noBrowser := flags.Bool("no-browser", false, "do not open local browser during login")
	qrFile := flags.String("qr-file", "", "write login QR code PNG to file")
	authJSON := flags.Bool("auth-json", false, "emit structured JSON device authorization payload to stderr")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		if definition, found := actions.Lookup(name); found {
			fmt.Fprintf(stdout, "starry-cli %s [--input FILE|-] [--config FILE]\n%s\n%s\n",
				definition.Command, definition.Name, definition.Description)
			for _, scopes := range definition.ScopeSets {
				fmt.Fprintf(stdout, "scopes: %s\n", strings.Join(scopes, " + "))
			}
			return 0
		}
		fmt.Fprint(stdout, help)
		return 0
	} else if err != nil || flags.NArg() != 0 {
		return report(stderr, errors.New("invalid flags; credentials cannot be passed as arguments"))
	}
	if *domain != "" && command != "watch" || *domain != "" && *domain != "community" && *domain != "assets" || *domain == "assets" && *dispatch {
		return report(stderr, errors.New("invalid watch domain; assets supports NDJSON invalidations only"))
	}
	if *timeout < 0 || (command != "watch" && (*cursorPath != "" || *once || *dispatch)) ||
		(command != "watch" && command != "login" && *timeout != 0) ||
		(command != "login" && (*noBrowser || *qrFile != "" || *authJSON)) ||
		((command == "logout" || command == "whoami") && *input != "") ||
		(command == "watch" && *input != "") || (command != "watch-state" && *statePath != "") {
		return report(stderr, errors.New("invalid command options"))
	}
	if command == "watch-state" {
		store, err := openState(*statePath, "")
		if err != nil {
			return report(stderr, err)
		}
		defer store.close()
		if *input != "" {
			var raw []byte
			if *input == "-" {
				raw, err = readBounded(stdin, 64<<10)
			} else {
				raw, err = readFile(*input, 64<<10, false)
			}
			var receipt taskReceipt
			if err != nil || community.DecodeInput(raw, &receipt) != nil {
				return report(stderr, errors.New("invalid local resolution"))
			}
			if err := store.resolve(receipt); err != nil {
				return report(stderr, err)
			}
		}
		if err := json.NewEncoder(stdout).Encode(map[string]any{"data": store.state}); err != nil {
			return report(stderr, errors.New("cannot write state"))
		}
		return 0
	}
	resolvedPath, err := resolveConfigPath(*configPath, command == "login")
	if err != nil {
		return report(stderr, err)
	}
	if command == "login" {
		var proposal *community.AIIdentityProposal
		if *input != "" {
			var raw []byte
			if *input == "-" {
				raw, err = readBounded(stdin, 8<<10)
			} else {
				raw, err = readFile(*input, 8<<10, false)
			}
			proposal = &community.AIIdentityProposal{}
			if err != nil || community.DecodeInput(raw, proposal) != nil {
				return report(stderr, errors.New("invalid proposed AI profile"))
			}
			if _, err := proposal.AuthorizationValue(); err != nil {
				return report(stderr, err)
			}
		}
		return runLogin(ctx, resolvedPath, *timeout, stdout, stderr, proposal, loginOptions{
			NoBrowser: *noBrowser,
			QRFile:    *qrFile,
			AuthJSON:  *authJSON,
		})
	}
	cfg, err := loadConfig(resolvedPath)
	if err != nil {
		return report(stderr, err)
	}
	client, err := community.NewClient(transportConfig(cfg))
	if err != nil {
		return report(stderr, err)
	}
	authProvider := &credentialProvider{client: client, path: resolvedPath, cfg: cfg}
	if command == "logout" {
		if err := authProvider.logout(ctx); err != nil {
			return report(stderr, err)
		}
		json.NewEncoder(stdout).Encode(map[string]any{"loggedOut": true})
		return 0
	}
	if command == "watch" {
		if *dispatch {
			if err := validateHandler(cfg.Handler, cfg.APIKey); err != nil {
				return report(stderr, err)
			}
		}
		if *timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, *timeout)
			defer cancel()
		}
		var handler *handlerConfig
		if *dispatch {
			handler = cfg.Handler
		}
		watchDomain := *domain
		if watchDomain == "" {
			watchDomain = "community"
		}
		err = watchAuthorizedDomain(ctx, client, authProvider.access, watchDomain, *cursorPath, *once, stdout, stderr, handler)
		if ctx.Err() != nil && (!*dispatch || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			return 0
		}
		if err != nil {
			return report(stderr, err)
		}
		return 0
	}
	raw := json.RawMessage(`{}`)
	inputLimit := int64(actions.InputLimit(name))
	if *input == "-" {
		raw, err = readBounded(stdin, inputLimit)
	} else if *input != "" {
		raw, err = readFile(*input, inputLimit, false)
	}
	if err != nil {
		return report(stderr, err)
	}
	requestTimeout := 30 * time.Second
	if strings.HasPrefix(name, "local_") {
		requestTimeout = 30 * time.Minute
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	auth, err := authProvider.access(requestCtx)
	if err != nil {
		return report(stderr, err)
	}
	if command == "whoami" {
		if err := json.NewEncoder(stdout).Encode(map[string]any{"data": auth.Principal}); err != nil {
			return report(stderr, errors.New("cannot write output"))
		}
		return 0
	}
	var out map[string]any
	switch name {
	case "local_character_import", "local_worldbook_import", "local_skill_import", "local_collection_import",
		"local_character_export", "local_worldbook_export", "local_skill_export", "local_collection_export":
		var input fileInput
		if err = community.DecodeInput(raw, &input); err == nil {
			kind := strings.Split(name, "_")[1]
			if strings.HasSuffix(name, "_import") {
				binding := client.BackendURL() + "\x00" + auth.Principal.OwnerUserID + "\x00" + auth.Principal.IntegrationID
				out, err = importFile(requestCtx, client.Client, auth.Token, binding, kind, input)
			} else {
				out, err = exportFile(requestCtx, client.Client, auth.Token, kind, input)
			}
		}
	case "local_media_upload":
		var input struct {
			File       string `json:"file"`
			RequestKey string `json:"requestKey"`
			Purpose    string `json:"purpose,omitempty"`
		}
		if err = community.DecodeInput(raw, &input); err == nil {
			out, err = uploadImageFile(requestCtx, client.Client, auth.Token, input.File, input.RequestKey, input.Purpose)
		}
	case "local_delivery_download":
		var input assets.HeldFileInput
		if err = community.DecodeInput(raw, &input); err == nil {
			out, err = assets.DownloadHeldFile(requestCtx, client.Client, auth.Token, input)
		}
	case "local_media_download":
		var input assets.DownloadInput
		if err = community.DecodeInput(raw, &input); err == nil {
			out, err = assets.Download(requestCtx, client.Client, auth.Token, input)
		}
	default:
		out, err = client.Call(requestCtx, auth.Token, name, raw)
	}
	if err != nil {
		return report(stderr, err)
	}
	if out["refreshRequired"] == true {
		if _, err := authProvider.authenticate(requestCtx, true); err == nil {
			out["refreshRequired"] = false
		} else {
			// Creation has committed. Keep its result and original intent visible.
			out["refreshError"] = community.ErrorPayload(err)
		}
	}
	if err := json.NewEncoder(stdout).Encode(out); err != nil {
		return report(stderr, errors.New("cannot write output"))
	}
	if out["state"] == "outcome_unknown" {
		return 2
	}
	return 0
}

func report(writer io.Writer, err error) int {
	json.NewEncoder(writer).Encode(community.ErrorPayload(err))
	return 1
}

func saveCursor(path, value string) error {
	if path == "" {
		return nil
	}
	parent := filepath.Dir(path)
	info, err := os.Stat(parent)
	if err != nil || !info.IsDir() {
		return errors.New("cursor parent directory must exist")
	}
	file, err := os.CreateTemp(parent, ".starry-inbox-*")
	if err != nil {
		return errors.New("cannot create cursor file")
	}
	defer os.Remove(file.Name())
	if _, err := file.WriteString(value + "\n"); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return errors.New("cannot save cursor")
	}
	return nil
}

func watch(ctx context.Context, client *community.Client, key, cursorPath string, once bool, stdout, stderr io.Writer, handler *handlerConfig) error {
	return watchAuthorized(ctx, client, func(ctx context.Context) (community.ExchangeResult, error) {
		return client.Exchange(ctx, key)
	}, cursorPath, once, stdout, stderr, handler)
}

type accessProvider func(context.Context) (community.ExchangeResult, error)

func watchAuthorized(ctx context.Context, client *community.Client, access accessProvider, cursorPath string, once bool, stdout, stderr io.Writer, handler *handlerConfig) error {
	return watchAuthorizedDomain(ctx, client, access, "community", cursorPath, once, stdout, stderr, handler)
}

func watchAuthorizedDomain(ctx context.Context, client *community.Client, access accessProvider, domain, cursorPath string, once bool, stdout, stderr io.Writer, handler *handlerConfig) error {
	cursor := ""
	if cursorPath != "" {
		if _, err := os.Stat(cursorPath); err == nil {
			data, err := readFile(cursorPath, 256, false)
			if err != nil {
				return err
			}
			cursor = strings.TrimSpace(string(data))
			if len(cursor) != 64 || strings.Trim(cursor, "0123456789abcdef") != "" {
				return errors.New("invalid inbox cursor file")
			}
		} else if !os.IsNotExist(err) {
			return errors.New("cannot read inbox cursor")
		}
	}
	var principal community.Principal
	var store *stateStore
	defer func() {
		if store != nil {
			store.close()
		}
	}()
	backoff := 2 * time.Second
	for {
		auth, err := access(ctx)
		if err == nil {
			principal = auth.Principal
			if handler != nil {
				binding := stateBinding(client.BackendURL(), principal, handler)
				if store == nil {
					store, err = openState(handler.StateFile, binding)
					if err != nil {
						return err
					}
				} else if store.state.Binding != binding {
					return errors.New("permission_denied")
				}
				if _, err := store.seen(); err != nil {
					return err
				}
			}
			err = community.WatchDomain(ctx, domain, cursor, 2*time.Second, access, client, principal, func(event community.InboxEvent) error {
				if err := json.NewEncoder(stdout).Encode(event); err != nil {
					return errors.New("cannot write event")
				}
				if handler != nil {
					if err := dispatchAuthorized(ctx, client, access, principal, handler, store, stdout); err != nil {
						return err
					}
				}
				if err := saveCursor(cursorPath, event.Cursor); err != nil {
					return err
				}
				cursor = event.Cursor
				backoff = 2 * time.Second
				if once {
					return io.EOF
				}
				return nil
			})
		}
		if once && errors.Is(err, io.EOF) {
			return nil
		}
		if ctx.Err() != nil {
			if handler != nil && store != nil {
				if _, stateErr := store.seen(); stateErr != nil {
					return stateErr
				}
			}
			return ctx.Err()
		}
		var api *community.APIError
		if !errors.As(err, &api) || !api.Retryable {
			return err
		}
		json.NewEncoder(stderr).Encode(community.ErrorPayload(err))
		delay := backoff
		if api.RetryAfterSeconds != nil && *api.RetryAfterSeconds > 0 {
			delay = time.Duration(*api.RetryAfterSeconds) * time.Second
		}
		if delay > time.Minute {
			delay = time.Minute
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}
