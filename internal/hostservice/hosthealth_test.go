package hostservice

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/agentstatus"
	"github.com/ourchive/ourchive/internal/hosthealth"
	"github.com/ourchive/ourchive/internal/ipc"
)

type healthEngine struct {
	fakeEngine
	got []hosthealth.ActionRequest
}

func (h *healthEngine) HostHealth() hosthealth.Report {
	return hosthealth.Report{GraceSeconds: 60, Hubs: []hosthealth.HubReport{{HubURL: "https://a.example", Shares: []hosthealth.ShareView{{ID: "m1", Status: hosthealth.StatusUnavailable}}}}}
}

func (h *healthEngine) HostHealthAction(_ context.Context, req hosthealth.ActionRequest) (string, error) {
	h.mu.Lock()
	h.got = append(h.got, req)
	h.mu.Unlock()
	if req.Action == hosthealth.ActionRemove {
		return "", errors.New("removal is only offered after the grace period")
	}
	return "done", nil
}

func TestHostHealthOverIPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	serve := func(e Engine) *ipc.Client {
		s := ipc.NewServer("test", "dev")
		Register(s, e)
		l, err := ipc.Listen(filepath.Join(t.TempDir(), "s.sock"))
		if err != nil {
			t.Fatal(err)
		}
		go func() { _ = s.Serve(ctx, l) }()
		c, err := ipc.Dial(ctx, l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}

	e := &healthEngine{fakeEngine: fakeEngine{board: agentstatus.NewBoard()}}
	c := serve(e)
	var rep hosthealth.Report
	if err := c.Call(ctx, "host-health", nil, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.GraceSeconds != 60 || len(rep.Hubs) != 1 || rep.Hubs[0].Shares[0].Status != hosthealth.StatusUnavailable {
		t.Fatalf("report: %+v", rep)
	}
	var res struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	if err := c.Call(ctx, "host-health-action", hosthealth.ActionRequest{HubURL: "https://a.example", Action: "ignore", MountID: "m1"}, &res); err != nil || !res.OK || res.Message != "done" {
		t.Fatalf("ignore: %+v %v", res, err)
	}
	err := c.Call(ctx, "host-health-action", hosthealth.ActionRequest{HubURL: "https://a.example", Action: "remove", MountID: "m1"}, &res)
	var ie *ipc.Error
	if !errors.As(err, &ie) || !strings.Contains(ie.Message, "grace") {
		t.Fatalf("refused removal: %v", err)
	}
	if err := c.Call(ctx, "host-health-action", map[string]string{}, &res); err == nil {
		t.Fatal("an empty request was accepted")
	}

	// An engine without host health doesn't offer the methods.
	plain := serve(&fakeEngine{board: agentstatus.NewBoard()})
	if err := plain.Call(ctx, "host-health", nil, &rep); !errors.As(err, &ie) || ie.Code != ipc.CodeUnknownMethod {
		t.Fatalf("plain engine: %v", err)
	}
}
