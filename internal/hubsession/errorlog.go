package hubsession

import (
	"bytes"
	"context"
	"log"
)

// proxyErrorLog is the reverse proxies' ErrorLog. In the app's window the webview calls the
// handler directly, not through an http.Server, so when the webview gives up on a response (a
// long-poll it cancelled, a page it left) ReverseProxy can't abort the handler and logs
// "suppressing panic for copyResponse error in test; copy error: context canceled" instead, once
// for each. That's normal, so it's dropped; anything else still reaches the log.
var proxyErrorLog = log.New(quietCanceled{}, "", 0)

type quietCanceled struct{}

func (quietCanceled) Write(p []byte) (int, error) {
	if !bytes.Contains(p, []byte(context.Canceled.Error())) {
		log.Printf("hub proxy: %s", bytes.TrimRight(p, "\n"))
	}
	return len(p), nil
}
