package main

import (
	"net"
	"testing"

	"sluice/cli/policy"
)

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func TestListenProxyReleasesPortsOnFailure(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()

	socks := freePort(t)
	_, err = listenProxy(socks, []forwardSpec{{listen: busy.Addr().String(), host: "db.example", port: 5432}})
	if err == nil {
		t.Fatal("want an error for the busy forward port")
	}
	// The SOCKS port bound before the failure must be free again.
	ln, err := net.Listen("tcp", socks)
	if err != nil {
		t.Fatalf("SOCKS port still held after failure: %v", err)
	}
	ln.Close()
}

func TestMergeForwardsConfigFirst(t *testing.T) {
	pol := &policy.Policy{Forwards: []policy.Forward{{Listen: "127.0.0.1:25432", Host: "db.example", Port: 5432}}}
	got := mergeForwards(pol, []forwardSpec{{listen: "127.0.0.1:25433", host: "db2.example", port: 5432}})
	if len(got) != 2 || got[0].listen != "127.0.0.1:25432" || got[1].listen != "127.0.0.1:25433" {
		t.Errorf("got %+v", got)
	}
}
