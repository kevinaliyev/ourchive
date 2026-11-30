package clientcore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/ourchive/ourchive/internal/hosthealth"
)

type healthAgent struct {
	*fakeAgent
	got []hosthealth.ActionRequest
}

func (a *healthAgent) HostHealthReport(context.Context) (hosthealth.Report, error) {
	return hosthealth.Report{GraceSeconds: 604800, Hubs: []hosthealth.HubReport{{HubURL: "https://hub.example", Connected: true}}}, nil
}

func (a *healthAgent) HostHealthAction(_ context.Context, req hosthealth.ActionRequest) (string, error) {
	a.got = append(a.got, req)
	if req.Action == hosthealth.ActionRemove {
		return "", errors.New("removal is only offered after the grace period")
	}
	return "Relinked.", nil
}

func TestBridgeHostHealth(t *testing.T) {
	h := newHarness(t, true)
	hdr := map[string]string{"X-Ourchive-Client": "1", "Content-Type": "application/json"}

	// An agent without host health (or none at all) has no page.
	if resp, _ := h.do(t, http.MethodGet, "/_client/host-health", nil, nil); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("without host health: HTTP %d", resp.StatusCode)
	}

	agent := &healthAgent{fakeAgent: h.agent}
	h.core.opts.Agent = agent
	resp, body := h.do(t, http.MethodGet, "/_client/host-health", nil, nil)
	var rep hosthealth.Report
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &rep) != nil || rep.GraceSeconds != 604800 || len(rep.Hubs) != 1 {
		t.Fatalf("report: HTTP %d %s", resp.StatusCode, body)
	}

	req := map[string]string{"hub_url": "https://hub.example", "action": "relink", "mount_id": "m1", "path": `E:\Media`}
	if resp, _ := h.do(t, http.MethodPost, "/_client/host-health/action", req, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("an action without the bridge header: HTTP %d", resp.StatusCode)
	}
	resp, body = h.do(t, http.MethodPost, "/_client/host-health/action", req, hdr)
	if resp.StatusCode != http.StatusOK || len(agent.got) != 1 || agent.got[0].Path != `E:\Media` || agent.got[0].MountID != "m1" {
		t.Fatalf("relink: HTTP %d %s %+v", resp.StatusCode, body, agent.got)
	}
	resp, body = h.do(t, http.MethodPost, "/_client/host-health/action", map[string]string{"hub_url": "https://hub.example", "action": "remove", "mount_id": "m1"}, hdr)
	if resp.StatusCode != http.StatusBadRequest || !json.Valid(body) {
		t.Fatalf("refused removal: HTTP %d %s", resp.StatusCode, body)
	}
	if resp, _ := h.do(t, http.MethodPost, "/_client/host-health/action", map[string]string{}, hdr); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty action: HTTP %d", resp.StatusCode)
	}
}
