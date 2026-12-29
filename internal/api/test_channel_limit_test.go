// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNotificationChannelTestRateLimit(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	e := newEnv(t)
	ch := createChannel(t, e, admin, webhookBody("hook", srv.URL+"/notify", nil))
	id := ch.Id.String()
	for i := range 5 {
		res := e.do("POST", channelsPath+"/"+id+"/test", admin, nil)
		if res.code != http.StatusOK {
			t.Fatalf("test %d = %d %s, want 200", i+1, res.code, res.body)
		}
	}
	res := e.do("POST", channelsPath+"/"+id+"/test", admin, nil)
	if res.code != http.StatusTooManyRequests {
		t.Fatalf("6th test = %d %s, want 429", res.code, res.body)
	}
}
