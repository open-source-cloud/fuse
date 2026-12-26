package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/open-source-cloud/fuse/internal/app/config"
	"github.com/open-source-cloud/fuse/internal/cliconfig"
	"github.com/open-source-cloud/fuse/pkg/fuse"
	"github.com/spf13/cobra"
)

const (
	localURL = cliconfig.LocalURL
	// doctorTimeout bounds each call.
	doctorTimeout = 10 * time.Second
	// slowAnswer is when a server is worth a warning.
	slowAnswer = 2 * time.Second
	// doctorRunID is the id of a run that does not exist.
	doctorRunID = "fuse-doctor"
)

// Results of a check.
const (
	checkOK      = "ok"
	checkWarning = "warning"
	checkFailed  = "failed"
)

// check is one thing doctor looked at.
type check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	// Fix is what to do about it.
	Fix string `json:"fix,omitempty"`
}

func newDoctorCommand() *cobra.Command {
	var server string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Find out why a command does not reach an engine, and how to fix it",
		Long: "Checks the saved servers, the engine, the API key and what it may do, and MCP. It changes nothing. It exits with " +
			"an error when a check fails, and not because of warnings.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			quietLog(cmd)
			checks := diagnose(cmd.Context(), server)
			if asJSON {
				if err := printJSON(cmd.OutOrStdout(), checks); err != nil {
					return err
				}
			} else {
				printChecks(cmd.OutOrStdout(), checks)
			}
			failed := func(c check) bool { return c.Status == checkFailed }
			if slices.ContainsFunc(checks, failed) {
				return errors.New("something needs fixing")
			}
			return nil
		},
	}
	addServerFlag(cmd, &server)
	addJSONFlag(cmd, &asJSON)
	return cmd
}

func printChecks(w io.Writer, checks []check) {
	marks := map[string]string{checkOK: green("ok     "), checkWarning: yellow("warning"), checkFailed: red("failed ")}
	for _, c := range checks {
		say(w, "%s  %s: %s", marks[c.Status], bold(c.Name), c.Detail)
		if c.Fix != "" {
			say(w, "         %s", c.Fix)
		}
	}
}

// diagnose runs the checks in order and leaves out the ones that a failure makes pointless.
func diagnose(ctx context.Context, flag string) []check {
	store, err := cliconfig.DefaultStore()
	if err != nil {
		return []check{{"Saved servers", checkFailed, err.Error(), "Set " + cliconfig.PathEnv + " to the path of a file"}}
	}
	cfg, err := store.Load()
	if err != nil {
		return []check{{"Saved servers", checkFailed, err.Error(), ""}}
	}
	checks := []check{checkSavedServers(store, cfg)}

	server, err := resolveServer(cfg, flag)
	if err != nil {
		return append(checks, check{"Server", checkFailed, err.Error(), ""})
	}
	t, keyErr := withKey(store, server)
	checks = append(checks, check{"Server", checkOK, t.String() + serverReason(flag), ""})
	if t.loopback() {
		checks = append(checks, checkTesseract(), checkFFmpeg())
	}

	reached := checkEngine(ctx, t)
	checks = append(checks, reached)
	if reached.Status == checkFailed {
		return checks
	}
	if keyErr != nil {
		return append(checks, check{"API key", checkFailed, keyErr.Error(), ""})
	}
	key := checkKey(ctx, t)
	checks = append(checks, key)
	if key.Status == checkFailed {
		return checks
	}
	return append(checks, checkReady(ctx, t), checkMCP(ctx, t))
}

func serverReason(flag string) string {
	switch {
	case flag != "":
		return ", from --server"
	case os.Getenv(serverEnv) != "":
		return ", from " + serverEnv
	default:
		return ""
	}
}

func checkSavedServers(store *cliconfig.Store, cfg *cliconfig.Config) check {
	c := check{Name: "Saved servers", Status: checkOK, Detail: fmt.Sprintf("%d in %s", len(cfg.Servers), store.Path)}
	keyInFile := slices.ContainsFunc(cfg.Servers, func(s cliconfig.Server) bool { return s.Key != "" })
	info, err := os.Stat(store.Path)
	if err != nil || runtime.GOOS == "windows" || !keyInFile {
		return c
	}
	if info.Mode().Perm()&0o077 != 0 {
		c.Status, c.Detail = checkFailed, store.Path+" has an API key and other users of this computer can read it"
		c.Fix = "chmod 600 " + store.Path
	}
	return c
}

// checkTesseract and checkFFmpeg look for the programs an engine on this computer runs that are not
// inside fuse.
func checkTesseract() check {
	if _, err := exec.LookPath(config.Instance().OCR.TesseractPath); err != nil {
		return check{"Tesseract", checkWarning, "not installed, so ocr/tesseract nodes fail on this computer", "Install tesseract only if you use OCR"}
	}
	return check{"Tesseract", checkOK, "installed, for ocr/tesseract nodes", ""}
}

func checkFFmpeg() check {
	if worker := config.Instance().Media.WorkerURL; worker != "" {
		return check{"FFmpeg", checkOK, "not needed here: the media nodes run in the worker at " + worker, ""}
	}
	for _, program := range []string{config.Instance().Media.FFmpegPath, config.Instance().Media.FFprobePath} {
		if _, err := exec.LookPath(program); err != nil {
			return check{"FFmpeg", checkWarning, program + " is not installed, so media nodes fail on this computer", "Install ffmpeg only if you edit video, audio or images"}
		}
	}
	return check{"FFmpeg", checkOK, "installed, for media nodes", ""}
}

func checkEngine(ctx context.Context, t target) check {
	const name = "Engine"
	client, err := t.client()
	if err != nil {
		return check{name, checkFailed, err.Error(), ""}
	}
	ctx, cancel := context.WithTimeout(ctx, doctorTimeout)
	defer cancel()
	start := time.Now()
	health, err := client.Health(ctx)
	took := time.Since(start).Round(time.Millisecond)
	switch {
	case fuse.StatusCode(err) != 0 || (err != nil && !isURLError(err)) || (err == nil && health.Message != "OK"):
		return check{name, checkFailed, "something answers at this address, but it is not a healthy Fuse engine", "Check the address. If there is a proxy in front, add its path, for example https://example.com/fuse"}
	case err != nil:
		return check{name, checkFailed, unreachableReason(err), unreachableFix(err, t)}
	case took > slowAnswer:
		return check{name, checkWarning, fmt.Sprintf("answers, but took %s", took), "It may have been asleep. Run fuse doctor again"}
	default:
		return check{name, checkOK, fmt.Sprintf("answered in %s", took), ""}
	}
}

func isURLError(err error) bool {
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}

// unreachableReason leaves out the request, which people did not write.
func unreachableReason(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err.Error()
	}
	return err.Error()
}

func unreachableFix(err error, t target) string {
	var dnsErr *net.DNSError
	var netErr net.Error
	switch {
	case t.loopback():
		return "No engine is running there. Start one with fuse dev, or use a saved server: fuse servers"
	case errors.As(err, &dnsErr):
		return "The name of the server was not found. Check the address and your connection or VPN"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "Nothing answered in time. Check that the engine is up, and firewalls and VPN"
	default:
		return "Check the address and that the engine is up"
	}
}

func checkKey(ctx context.Context, t target) check {
	const name = "API key"
	client, err := t.client()
	if err != nil {
		return check{name, checkFailed, err.Error(), ""}
	}
	ctx, cancel := context.WithTimeout(ctx, doctorTimeout)
	defer cancel()
	from := "no key, and the engine asks for none"
	if t.Key != "" {
		from = "accepted, from " + t.KeyFrom
	}
	if _, err := client.ListEnvironments(ctx); err != nil {
		switch {
		case fuse.IsUnauthorized(err) && t.Key == "":
			return check{name, checkFailed, "the engine asks for a key and there is none", "Save it with fuse servers add, or set " + apiKeyEnv}
		case fuse.IsUnauthorized(err):
			return check{name, checkFailed, "the engine refused the key from " + t.KeyFrom, "It was revoked, it expired or it belongs to another engine. Create one with fuse api-keys create"}
		default:
			return check{name, checkFailed, err.Error(), ""}
		}
	}
	// Cancelling a run that does not exist changes nothing, and is refused first without the write scope.
	if _, err := client.CancelWorkflow(ctx, doctorRunID, ""); fuse.IsForbidden(err) {
		return check{name, checkWarning, from + ". It can only read", "To run and publish workflows, use a key with the write scope"}
	}
	return check{name, checkOK, from, ""}
}

func checkReady(ctx context.Context, t target) check {
	const name = "Readiness"
	client, err := t.client()
	if err != nil {
		return check{name, checkFailed, err.Error(), ""}
	}
	ctx, cancel := context.WithTimeout(ctx, doctorTimeout)
	defer cancel()
	ready, err := client.Ready(ctx)
	if err == nil {
		return check{name, checkOK, "the engine takes work", ""}
	}
	if ready == nil {
		return check{name, checkWarning, "could not ask: " + err.Error(), ""}
	}
	failing := make([]string, 0, len(ready.Checks))
	for part, state := range ready.Checks {
		if state != "ok" {
			failing = append(failing, part+": "+state)
		}
	}
	slices.Sort(failing)
	return check{name, checkFailed, "the engine is not ready. " + strings.Join(failing, ", "), "Look at the log of the engine"}
}

// checkMCP opens an MCP session, which AI agents do first.
func checkMCP(ctx context.Context, t target) check {
	const name = "MCP"
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18",` +
		`"capabilities":{},"clientInfo":{"name":"fuse-doctor","version":"1"}}}`
	ctx, cancel := context.WithTimeout(ctx, doctorTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.URL+"/mcp", strings.NewReader(initialize))
	if err != nil {
		return check{name, checkWarning, err.Error(), ""}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if t.Key != "" {
		req.Header.Set("Authorization", "Bearer "+t.Key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return check{name, checkWarning, unreachableReason(err), ""}
	}
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return check{name, checkOK, "AI agents can connect at " + t.URL + "/mcp. For Claude Code: fuse mcp install claude", ""}
	case http.StatusNotFound:
		return check{name, checkWarning, "off, so AI agents cannot connect", "Start the engine with MCP_ENABLED=true"}
	default:
		return check{name, checkWarning, fmt.Sprintf("answered %s", resp.Status), "A proxy in front may refuse the path /mcp"}
	}
}
