// Package clientapp runs the Filecloud client and transitional server-command compatibility entry.
package clientapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mingming-cn/filecloud/internal/auth"
	"github.com/mingming-cn/filecloud/internal/cliconfig"
	"github.com/mingming-cn/filecloud/internal/opslog"
	"github.com/mingming-cn/filecloud/internal/serverapp"
)

const _clientRequestPeriod = 3 * time.Minute

// BuildInfo identifies one compiled Filecloud client executable.
type BuildInfo struct {
	Version   string
	Commit    string
	BuildDate string
}

// Run executes one client command or a transitional server compatibility command.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, build BuildInfo) (retErr error) {
	originalArgs := args
	prefix, args, err := cliconfig.SplitLeading(args)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return errors.New("usage: filecloud-client <version|init|serve|gc|integrity|user|login|logout|library> [options]")
	}
	command := args[0]
	if command == "--machine" {
		return runMachine(ctx, slices.Concat(prefix, args[1:]), stdin, stdout, build)
	}
	switch command {
	case "version", "check-server", "login", "logout", "library":
	default:
		return serverapp.Run(ctx, "filecloud-client", originalArgs, stdin, stdout, stderr, serverBuildInfo(build))
	}
	logger := log.New(stderr, "", 0)
	opslog.Info(logger, command, "", "start")
	defer func() {
		if retErr != nil {
			opslog.Error(logger, command, "", "complete", retErr)
			return
		}
		opslog.Info(logger, command, "", "complete")
	}()

	leafArgs := args[1:]
	if len(prefix) != 0 {
		leafArgs = slices.Concat(prefix, leafArgs)
	}
	switch command {
	case "version":
		flags := cliconfig.NewFlagSet("version", io.Discard)
		if err := flags.Parse(leafArgs); errors.Is(err, cliconfig.ErrConfig) {
			return err
		} else if err != nil || flags.NArg() != 0 || (len(leafArgs) != 0 && flags.NFlag() == 0) {
			return errors.New("usage: filecloud-client version")
		}
		return json.NewEncoder(stdout).Encode(struct {
			Version   string
			Commit    string
			BuildDate string
		}{Version: build.Version, Commit: build.Commit, BuildDate: build.BuildDate})
	case "check-server":
		return checkServer(ctx, leafArgs, stdout, stderr)
	case "login":
		return runLogin(ctx, leafArgs, stdin, stdout, stderr, false)
	case "logout":
		return runLogout(ctx, leafArgs, stdin, stderr)
	case "library":
		return runLibraryCommand(ctx, args[1:], prefix, stdin, stdout, stderr, libraryClientConfig{})
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return Run(ctx, args, stdin, stdout, stderr, BuildInfo{
		Version: "dev", Commit: "unknown", BuildDate: "unknown",
	})
}

func serverBuildInfo(build BuildInfo) serverapp.BuildInfo {
	return serverapp.BuildInfo{Version: build.Version, Commit: build.Commit, BuildDate: build.BuildDate}
}

var (
	errLoginTOTPCode    = errors.New("login requires a fresh authenticator code on the second input line with --totp-stdin")
	errLoginTOTPLimited = errors.New("too many authenticator code attempts; try again in 5 minutes")
	errLoginExpired     = errors.New("pending login expired or invalid")
)

func runLogin(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, staged bool) error {
	command := "login"
	if staged {
		command = "login-start"
	}
	flags := cliconfig.NewFlagSet(command, stderr)
	server := flags.String("server", "", "Filecloud server URL")
	username := flags.String("username", "", "Username")
	deviceName := flags.String("device-name", "", "Device name")
	passwordStdin := flags.Bool("password-stdin", false, "Read password from standard input")
	totpStdin := flags.Bool("totp-stdin", false, "Read the 6-digit authenticator code on the second standard input line")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *server == "" || *username == "" || *deviceName == "" || !*passwordStdin || (staged && *totpStdin) || flags.NArg() != 0 {
		return errors.New("usage: filecloud-client login --server url --username name --device-name name --password-stdin [--totp-stdin]")
	}
	base, err := validateServerURL(*server)
	if err != nil {
		return err
	}
	password, code, err := readLoginCredentials(stdin, *totpStdin)
	if err != nil {
		return err
	}
	defer clear(password)
	defer clear(code)
	body, err := json.Marshal(struct {
		Username   string
		Password   string
		DeviceName string
		TOTPCode   string `json:"TOTPCode,omitempty"`
	}{Username: *username, Password: string(password), DeviceName: *deviceName, TOTPCode: string(code)})
	if err != nil {
		return fmt.Errorf("encode login request: %w", err)
	}
	defer clear(body)
	return sendLoginRequest(ctx, base.JoinPath("v1/sessions"), body, stdout, staged)
}

// completeDesktopLogin takes a single JSON line containing only the ticket and code.
func completeDesktopLogin(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	flags := cliconfig.NewFlagSet("login-totp", io.Discard)
	server := flags.String("server", "", "Filecloud server URL")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return errors.New("invalid login-totp arguments")
	}
	base, err := validateServerURL(*server)
	if err != nil {
		return err
	}
	body, err := readLineSecret(stdin, 4096, "pending login request")
	if err != nil {
		return err
	}
	defer clear(body)
	return sendLoginRequest(ctx, base.JoinPath("v1/sessions/totp"), body, stdout, false)
}

func sendLoginRequest(ctx context.Context, target *url.URL, body []byte, stdout io.Writer, staged bool) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create login request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if staged {
		request.Header.Set(auth.LoginFlowHeader, auth.LoginFlowTwoStep)
	}
	response, err := noRedirectClient().Do(request)
	if err != nil {
		return fmt.Errorf("login request: %w", err)
	}
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	closeErr := response.Body.Close()
	if readErr != nil {
		return errors.Join(fmt.Errorf("read login response: %w", readErr), closeResponseError("login", closeErr))
	}
	if closeErr != nil {
		return closeResponseError("login", closeErr)
	}
	if response.StatusCode != http.StatusOK && !(staged && response.StatusCode == http.StatusAccepted) {
		var reply struct{ RetCode int }
		if json.Unmarshal(responseBody, &reply) == nil {
			switch {
			case response.StatusCode == http.StatusUnauthorized && reply.RetCode == auth.SessionPendingCode:
				return errLoginExpired
			case response.StatusCode == http.StatusUnauthorized && reply.RetCode == auth.SessionTOTPCode:
				return errLoginTOTPCode
			case response.StatusCode == http.StatusTooManyRequests && reply.RetCode == auth.SessionTOTPLimitedCode:
				return errLoginTOTPLimited
			}
		}
		return remoteResponseError(fmt.Sprintf("login failed: server returned %d", response.StatusCode), response.StatusCode)
	}
	if _, err := stdout.Write(responseBody); err != nil {
		return fmt.Errorf("write login response: %w", err)
	}
	return nil
}

func runLogout(ctx context.Context, args []string, stdin io.Reader, stderr io.Writer) error {
	flags := cliconfig.NewFlagSet("logout", stderr)
	server := flags.String("server", "", "Filecloud server URL")
	tokenStdin := flags.Bool("token-stdin", false, "Read token from standard input")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *server == "" || !*tokenStdin || flags.NArg() != 0 {
		return errors.New("usage: filecloud-client logout --server url --token-stdin")
	}
	base, err := validateServerURL(*server)
	if err != nil {
		return err
	}
	token, err := readLineSecret(stdin, 4096, "token")
	if err != nil {
		return err
	}
	defer clear(token)
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, base.JoinPath("v1/sessions/current").String(), nil)
	if err != nil {
		return fmt.Errorf("create logout request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+string(token))
	response, err := noRedirectClient().Do(request)
	if err != nil {
		return fmt.Errorf("logout request: %w", err)
	}
	_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	closeErr := response.Body.Close()
	if readErr != nil {
		return errors.Join(fmt.Errorf("read logout response: %w", readErr), closeResponseError("logout", closeErr))
	}
	if closeErr != nil {
		return closeResponseError("logout", closeErr)
	}
	if response.StatusCode != http.StatusNoContent {
		return remoteResponseError(fmt.Sprintf("logout failed: server returned %s", response.Status), response.StatusCode)
	}
	return nil
}

func closeResponseError(operation string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("close %s response: %w", operation, err)
}

func readLoginCredentials(reader io.Reader, withTOTP bool) (password, code []byte, err error) {
	if !withTOTP {
		password, err = readPassword(reader)
		return password, nil, err
	}
	const maxInput = 1024 + 6 + 4 // Password and code, each followed by at most CRLF.
	input, err := io.ReadAll(io.LimitReader(reader, maxInput+1))
	defer clear(input)
	if err != nil {
		return nil, nil, fmt.Errorf("read login input: %w", err)
	}
	first, second, ok := bytes.Cut(input, []byte("\n"))
	if !ok || len(input) > maxInput {
		return nil, nil, errors.New("login input must contain the password and authenticator code on separate lines")
	}
	first = bytes.TrimSuffix(first, []byte("\r"))
	if bytes.ContainsRune(first, '\r') {
		return nil, nil, errors.New("password must be one line")
	}
	if err := auth.ValidatePassword(first); err != nil {
		return nil, nil, err
	}
	second = bytes.TrimSuffix(bytes.TrimSuffix(second, []byte("\n")), []byte("\r"))
	if len(second) != 6 || bytes.ContainsFunc(second, func(r rune) bool { return r < '0' || r > '9' }) {
		return nil, nil, errors.New("authenticator code must be six digits")
	}
	return bytes.Clone(first), bytes.Clone(second), nil
}

func readPassword(reader io.Reader) ([]byte, error) {
	password, err := readLineSecret(reader, 1024, "password")
	if err != nil {
		return nil, err
	}
	if err := auth.ValidatePassword(password); err != nil {
		return nil, err
	}
	return password, nil
}

func readLineSecret(reader io.Reader, maximum int, name string) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, int64(maximum+3)))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	data = bytes.TrimSuffix(data, []byte("\r\n"))
	data = bytes.TrimSuffix(data, []byte("\n"))
	if len(data) > maximum {
		return nil, fmt.Errorf("%s is too long", name)
	}
	if bytes.ContainsAny(data, "\r\n") {
		return nil, fmt.Errorf("%s must be one line", name)
	}
	return data, nil
}

func validateServerURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("server must be an absolute url without credentials, path, query, or fragment")
	}
	if parsed.Scheme != "https" {
		host := strings.ToLower(parsed.Hostname())
		ip := net.ParseIP(host)
		if parsed.Scheme != "http" || (host != "localhost" && (ip == nil || !ip.IsLoopback())) {
			return nil, errors.New("server must use https unless it is a loopback url")
		}
	}
	return parsed, nil
}

func noRedirectClient() *http.Client {
	return &http.Client{
		Timeout: _clientRequestPeriod,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
