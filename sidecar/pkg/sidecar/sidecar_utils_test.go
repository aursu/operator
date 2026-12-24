// This file is part of MinIO Operator
// Copyright (c) 2026 MinIO, Inc.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <http://www.gnu.org/licenses/>.

package sidecar

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"
)

// freeAddr returns a local address nothing listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

// waitListening waits until addr accepts connections.
func waitListening(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := net.Dial("tcp", addr); err == nil {
			_ = c.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s does not listen", addr)
}

// A stop (SIGTERM) shuts every server down and returns nil: the sidecar
// exits 0.
func TestServeUntilDone_Stop(t *testing.T) {
	a, b := &http.Server{Addr: freeAddr(t)}, &http.Server{Addr: freeAddr(t)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveUntilDone(ctx, a, b) }()
	waitListening(t, a.Addr)
	waitListening(t, b.Addr)

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("stop: got %v, want nil", err)
		}
	case <-time.After(sidecarShutdownTimeout + time.Second):
		t.Fatal("serveUntilDone did not return after the stop")
	}
	for _, addr := range []string{a.Addr, b.Addr} {
		if c, err := net.Dial("tcp", addr); err == nil {
			_ = c.Close()
			t.Errorf("%s still listens after the stop", addr)
		}
	}
}

// A server that cannot serve ends the others and is returned as an error:
// the sidecar exits non-zero, as before.
func TestServeUntilDone_ServerFails(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	good := &http.Server{Addr: freeAddr(t)}
	taken := &http.Server{Addr: busy.Addr().String()}

	done := make(chan error, 1)
	go func() { done <- serveUntilDone(context.Background(), good, taken) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a server on a taken address: got nil, want its error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveUntilDone did not return after a server failed")
	}
}
