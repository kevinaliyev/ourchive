package clientcore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/ourchive/ourchive/internal/agentstatus"
)

// pickerShell is a Shell with the window's folder and file picker.
type pickerShell struct {
	*fakeShell
	mu    sync.Mutex
	pick  string
	asked []bool // folder?
}

func (s *pickerShell) PickPath(folder bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, folder)
	return s.pick, nil
}

func TestBridgePickShowsThePickerInTheWindowAndApproves(t *testing.T) {
	h := newHarness(t, true)
	var approved []string
	h.core.opts.ApproveFolder = func(hubURL, path string) error {
		approved = append(approved, hubURL+"|"+path)
		return nil
	}
	h.agent.board.Update("https://hub.example", func(s *agentstatus.HubStatus) { s.State = agentstatus.StateConnected })
	hdr := map[string]string{bridgeHeader: "1", "Content-Type": "application/json"}
	pick := func(hubURL, kind string, header map[string]string) (*http.Response, map[string]any) {
		t.Helper()
		resp, body := h.do(t, http.MethodPost, "/_client/agent/pick", map[string]string{"hub_url": hubURL, "kind": kind}, header)
		var out map[string]any
		_ = json.Unmarshal(body, &out)
		return resp, out
	}

	// A shell without a picker can't do it here (the UI then asks the hub).
	if resp, _ := pick("https://hub.example", "folder", hdr); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("without a picker: HTTP %d", resp.StatusCode)
	}

	shell := &pickerShell{fakeShell: h.shell}
	h.core.shell = shell
	if resp, _ := pick("https://hub.example", "folder", nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("without the bridge header: HTTP %d", resp.StatusCode)
	}
	if resp, _ := pick("https://hub.example", "drive", hdr); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("an unknown kind: HTTP %d", resp.StatusCode)
	}
	if resp, _ := pick("https://other.example", "folder", hdr); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a hub this computer doesn't contribute to: HTTP %d", resp.StatusCode)
	}
	if len(shell.asked) != 0 {
		t.Fatalf("the picker opened for a refused request: %v", shell.asked)
	}

	// Cancelled: nothing is approved.
	if resp, out := pick("https://hub.example", "folder", hdr); resp.StatusCode != http.StatusOK || out["cancelled"] != true {
		t.Fatalf("cancelled: HTTP %d %v", resp.StatusCode, out)
	}
	if len(approved) != 0 {
		t.Fatalf("a cancelled pick approved %v", approved)
	}

	shell.pick = `C:\Photos`
	resp, out := pick("https://hub.example", "folder", hdr)
	if resp.StatusCode != http.StatusOK || out["path"] != `C:\Photos` || out["kind"] != "folder" || out["name"] == "" {
		t.Fatalf("folder: HTTP %d %v", resp.StatusCode, out)
	}
	if len(approved) != 1 || approved[0] != `https://hub.example|C:\Photos` {
		t.Fatalf("approved %v", approved)
	}
	shell.pick = `C:\clip.mp4`
	if resp, out := pick("https://hub.example", "file", hdr); resp.StatusCode != http.StatusOK || out["kind"] != "file" {
		t.Fatalf("file: HTTP %d %v", resp.StatusCode, out)
	}
	// The cancelled folder, the folder, the file.
	if want := []bool{true, true, false}; len(shell.asked) != 3 || shell.asked[0] != want[0] || shell.asked[1] != want[1] || shell.asked[2] != want[2] {
		t.Fatalf("picker asked for (folder?) %v, want %v", shell.asked, want)
	}
}

// stuckAgent stands in for an app service that holds sharing but doesn't answer.
type stuckAgent struct {
	*fakeAgent
	mu       sync.Mutex
	problem  string
	retryErr error
	calls    []string
}

func (a *stuckAgent) ServiceProblem() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.problem
}

func (a *stuckAgent) RetryService(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "retry")
	if a.retryErr != nil {
		return a.retryErr
	}
	a.problem = ""
	return nil
}

func (a *stuckAgent) StopService(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "stop")
	a.problem = ""
	return nil
}

func TestStuckServiceSaysWhyAndOffersAWayOut(t *testing.T) {
	h := newHarness(t, true)
	stuck := &stuckAgent{fakeAgent: h.agent, problem: "Ourchive's background service isn't answering.", retryErr: errors.New("still not answering")}
	h.core.opts.Agent = stuck

	st := h.core.Snapshot()
	if st.Platform.Contributor || !st.Platform.ServiceStuck || st.Platform.ContributorNote != stuck.problem {
		t.Fatalf("stuck platform = %+v", st.Platform)
	}
	if st.Agent == nil {
		t.Fatal("agent list must be [] for the UI, not null")
	}

	service := func(action string, header map[string]string) int {
		t.Helper()
		resp, _ := h.do(t, http.MethodPost, "/_client/agent/service", map[string]string{"action": action}, header)
		return resp.StatusCode
	}
	if code := service("retry", nil); code != http.StatusForbidden {
		t.Fatalf("without the bridge header: HTTP %d", code)
	}
	if code := service("restart", bridge); code != http.StatusBadRequest {
		t.Fatalf("an unknown action: HTTP %d", code)
	}
	if code := service("retry", bridge); code != http.StatusBadGateway {
		t.Fatalf("a retry that fails: HTTP %d", code)
	}
	if !h.core.Snapshot().Platform.ServiceStuck {
		t.Fatal("still stuck after a failed retry")
	}
	stuck.mu.Lock()
	stuck.retryErr = nil
	stuck.mu.Unlock()
	if code := service("retry", bridge); code != http.StatusOK {
		t.Fatalf("retry: HTTP %d", code)
	}
	if st := h.core.Snapshot(); !st.Platform.Contributor || st.Platform.ServiceStuck || st.Platform.ContributorNote != "" {
		t.Fatalf("after a retry that worked: %+v", st.Platform)
	}
	if code := service("stop", bridge); code != http.StatusConflict {
		t.Fatalf("once the service answers there is nothing to stop: HTTP %d", code)
	}

	stuck.mu.Lock()
	stuck.problem = "again"
	stuck.mu.Unlock()
	if code := service("stop", bridge); code != http.StatusOK {
		t.Fatalf("stop: HTTP %d", code)
	}
	if got := stuck.calls; len(got) != 3 || got[0] != "retry" || got[1] != "retry" || got[2] != "stop" {
		t.Fatalf("calls %v", got)
	}
}

// cliAgent stands in for the desktop app's take-over from `ourchive-agent`.
type cliAgent struct {
	mu    sync.Mutex
	note  string
	err   error
	calls int
}

func (a *cliAgent) CLIAgentNote() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.note
}

func (a *cliAgent) TakeOverFromCLI(context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	if a.err != nil {
		return "", a.err
	}
	a.note = ""
	return "taken over", nil
}

func TestTakeOverFromTheCommandLineAgent(t *testing.T) {
	h := newHarness(t, true)
	takeOver := func(header map[string]string) (int, map[string]any) {
		t.Helper()
		resp, body := h.do(t, http.MethodPost, "/_client/agent/service", map[string]string{"action": "take-over"}, header)
		var out map[string]any
		_ = json.Unmarshal(body, &out)
		return resp.StatusCode, out
	}

	// Without the hook (phones, the website's tests) there's nothing to take over.
	if code, _ := takeOver(bridge); code != http.StatusConflict {
		t.Fatalf("without a CLIAgent: HTTP %d", code)
	}

	cli := &cliAgent{note: "ourchive-agent starts at login here.", err: errors.New("couldn't stop it")}
	h.core.opts.CLIAgent = cli
	if st := h.core.Snapshot(); st.Platform.CLIAgent != cli.note || !st.Platform.Contributor {
		t.Fatalf("platform with ourchive-agent at login = %+v", st.Platform)
	}
	if code, _ := takeOver(nil); code != http.StatusForbidden {
		t.Fatalf("without the bridge header: HTTP %d", code)
	}
	if cli.calls != 0 {
		t.Fatal("a request without the bridge header took over")
	}
	if code, _ := takeOver(bridge); code != http.StatusBadGateway {
		t.Fatalf("a take-over that fails: HTTP %d", code)
	}
	if h.core.Snapshot().Platform.CLIAgent == "" {
		t.Fatal("the offer went away after a failed take-over")
	}

	cli.mu.Lock()
	cli.err = nil
	cli.mu.Unlock()
	if code, out := takeOver(bridge); code != http.StatusOK || out["message"] != "taken over" {
		t.Fatalf("take-over: HTTP %d %v", code, out)
	}
	if st := h.core.Snapshot(); st.Platform.CLIAgent != "" {
		t.Fatalf("still offered after taking over: %+v", st.Platform)
	}
	if code, _ := takeOver(bridge); code != http.StatusConflict || cli.calls != 2 {
		t.Fatalf("a second take-over: HTTP %d after %d calls", code, cli.calls)
	}
}
