//go:build windows

package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ourchive/ourchive/internal/devicekeys"
	"github.com/ourchive/ourchive/internal/hubsession"
	"github.com/ourchive/ourchive/internal/ipc"
)

// TestSpawnRealService starts a built app (OURCHIVE_TEST_APP_EXE) as the background service the
// way the window does, in a throwaway profile, connects, checks its hub sessions and proxy answer,
// and stops it. Skipped unless set.
func TestSpawnRealService(t *testing.T) {
	exe := os.Getenv("OURCHIVE_TEST_APP_EXE")
	if exe == "" {
		t.Skip("set OURCHIVE_TEST_APP_EXE to a built ourchive.exe")
	}
	short := filepath.Join(os.TempDir(), "ocspawn")
	_ = os.RemoveAll(short)
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	for _, k := range []string{"USERPROFILE", "HOME"} {
		t.Setenv(k, filepath.Join(short, "home"))
	}
	t.Setenv("LOCALAPPDATA", filepath.Join(short, "local"))
	t.Setenv("APPDATA", filepath.Join(short, "home", "AppData", "Roaming"))
	socket := filepath.Join(short, "local", "Ourchive", "service.sock")

	spawnService = func() error { return startDetached(exe, serviceFlag) }
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, hello, err := connectService(ctx, socket)
	if err != nil {
		t.Fatalf("connectService: %v", err)
	}
	if hello.Service != serviceName {
		t.Fatalf("hello %+v", hello)
	}
	var list []hubsession.Entry
	if err := c.Call(ctx, hubsession.MethodList, nil, &list); err != nil || len(list) != 0 {
		t.Fatalf("sessions = %v, %v", list, err)
	}
	if err := c.Call(ctx, hubsession.MethodSet, map[string]string{"hub_url": "http://nas.lan", "token": "x"}, nil); err == nil {
		t.Fatal("the service must refuse an insecure hub address")
	}
	// The service holds the device keys, in the profile's identity folder.
	device := devicekeys.NewRemote(c)
	if err := device.Ensure(ctx); err != nil {
		t.Fatalf("device.ensure: %v", err)
	}
	if _, err := os.Stat(filepath.Join(short, "home", ".config", "ourchive", "identity", "device.secret")); err != nil {
		t.Fatalf("device secret: %v", err)
	}
	if pub, err := device.PublicKey(ctx, "aaaaaaaaaaaaaaaaaaaaaaaaaa"); err != nil || len(pub) != 32 {
		t.Fatalf("device.pubkey: %v", err)
	}
	if err := device.Refresh(ctx); err != nil {
		t.Fatalf("device.hubs: %v", err)
	}
	if _, err := serviceTrayShown(ctx, c); err != nil {
		t.Fatalf("service.info: %v", err)
	}
	proxy := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return ipc.DialUpgrade(ctx, socket, hubsession.MethodProxy)
	}}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://service/_client/state", nil)
	req.Header.Set(hubsession.HeaderHub, "https://hub.example")
	if resp, err := proxy.Do(req); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("the proxy must refuse paths outside /api and /downloads: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
	if err := c.Call(ctx, "shutdown", nil, nil); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	waitGone(ctx, socket, 10*time.Second)
	if _, _, err := dialService(ctx, socket); err == nil {
		t.Fatal("the service didn't stop")
	}
}
