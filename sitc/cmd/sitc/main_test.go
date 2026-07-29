// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"flag"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"

	"go.chromium.org/build/siso/reapi"
)

func TestReapiDaemonFlags(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  reapi.Option
		want []string
	}{
		{
			name: "insecure backend forwards every resolved value",
			opt:  reapi.Option{Address: "10.0.0.1:50051", Instance: "default_instance", Insecure: true},
			want: []string{"--reapi_address=10.0.0.1:50051", "--reapi_cas_address=", "--reapi_instance=default_instance", "--reapi_insecure=true", "--reapi_tls_client_auth_cert=", "--reapi_tls_client_auth_key=", "--reapi_tls_ca_cert=", "--reapi_digest_function="},
		},
		{
			name: "secure backend forwards insecure=false so it wins over an insecure env",
			opt:  reapi.Option{Address: "rbe.example.com:443", Instance: "default_instance"},
			want: []string{"--reapi_address=rbe.example.com:443", "--reapi_cas_address=", "--reapi_instance=default_instance", "--reapi_insecure=false", "--reapi_tls_client_auth_cert=", "--reapi_tls_client_auth_key=", "--reapi_tls_ca_cert=", "--reapi_digest_function="},
		},
		{
			name: "separate CAS endpoint is forwarded",
			opt:  reapi.Option{Address: "exec.example.com:443", Instance: "default_instance", CASAddress: "cas.example.com:443"},
			want: []string{"--reapi_address=exec.example.com:443", "--reapi_cas_address=cas.example.com:443", "--reapi_instance=default_instance", "--reapi_insecure=false", "--reapi_tls_client_auth_cert=", "--reapi_tls_client_auth_key=", "--reapi_tls_ca_cert=", "--reapi_digest_function="},
		},
		{
			name: "mTLS and a non-default digest function are forwarded",
			opt:  reapi.Option{Address: "rbe.example.com:443", Instance: "default_instance", TLSClientAuthCert: "/c.pem", TLSClientAuthKey: "/k.pem", TLSCACert: "/ca.pem", DigestFunction: "blake3"},
			want: []string{"--reapi_address=rbe.example.com:443", "--reapi_cas_address=", "--reapi_instance=default_instance", "--reapi_insecure=false", "--reapi_tls_client_auth_cert=/c.pem", "--reapi_tls_client_auth_key=/k.pem", "--reapi_tls_ca_cert=/ca.pem", "--reapi_digest_function=blake3"},
		},
		{
			name: "empty option pins every value to its empty override",
			opt:  reapi.Option{},
			want: []string{"--reapi_address=", "--reapi_cas_address=", "--reapi_instance=", "--reapi_insecure=false", "--reapi_tls_client_auth_cert=", "--reapi_tls_client_auth_key=", "--reapi_tls_ca_cert=", "--reapi_digest_function="},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reapiDaemonFlags(tc.opt); !slices.Equal(got, tc.want) {
				t.Errorf("reapiDaemonFlags(%+v) = %v, want %v", tc.opt, got, tc.want)
			}
		})
	}

	var opt reapi.Option
	fs := flag.NewFlagSet("reapi", flag.ContinueOnError)
	opt.RegisterFlags(fs, nil)
	if err := fs.Parse(nil); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	opt.UpdateProjectID("")
	want := []string{"--reapi_address=remotebuildexecution.googleapis.com:443", "--reapi_cas_address=", "--reapi_instance=", "--reapi_insecure=false", "--reapi_tls_client_auth_cert=", "--reapi_tls_client_auth_key=", "--reapi_tls_ca_cert=", "--reapi_digest_function=sha256"}
	if got := reapiDaemonFlags(opt); !slices.Equal(got, want) {
		t.Errorf("reapiDaemonFlags after UpdateProjectID = %v, want %v", got, want)
	}
}

func TestCurrentBootID(t *testing.T) {
	id := currentBootID()
	if id == "" {
		t.Fatalf("currentBootID() = empty, want the kernel boot ID")
	}
	if got, want := len(id), 36; got != want {
		t.Errorf("len(boot ID %q) = %d, want %d", id, got, want)
	}
}

func TestProcessStartTime(t *testing.T) {
	start, err := processStartTime(os.Getpid())
	if err != nil {
		t.Fatalf("processStartTime(self): %v", err)
	}
	if start == 0 {
		t.Errorf("processStartTime(self) = 0, want > 0")
	}
	if _, err := processStartTime(1 << 30); err == nil {
		t.Errorf("processStartTime(bogus) succeeded, want error")
	}
}

func TestKillDaemonWithStartTime(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	start, err := processStartTime(pid)
	if err != nil {
		t.Fatalf("processStartTime(child): %v", err)
	}

	// Wrong recorded identity (a reused PID): must not signal.
	if err := stopDaemonGroup(pid, start+12345, currentBootID()); err == nil {
		t.Fatalf("stopDaemonGroup with wrong start time succeeded")
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("process was killed despite identity mismatch: %v", err)
	}

	// Matching identity: must kill.
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	if err := stopDaemonGroup(pid, start, currentBootID()); err != nil {
		t.Fatalf("stopDaemonGroup: %v", err)
	}
	<-waited
}

func TestMountInfo(t *testing.T) {
	// The root filesystem is always a mount.
	fstype, _, mounted, err := mountInfo("/")
	if err != nil {
		t.Fatalf("mountInfo(/): %v", err)
	}
	if !mounted {
		t.Fatalf("mountInfo(/) = not found, want a mount entry")
	}
	if fstype == "" {
		t.Errorf("mountInfo(/) fstype is empty")
	}
	// A fresh temp dir is not a mountpoint.
	if _, _, mounted, err := mountInfo(t.TempDir()); err != nil {
		t.Fatalf("mountInfo(tempdir): %v", err)
	} else if mounted {
		t.Errorf("mountInfo(tempdir) = found, want none")
	}
}

func TestUnescapeMountPath(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`/plain/path`, `/plain/path`},
		{`/with\040space`, `/with space`},
		{`/tab\011end`, "/tab\tend"},
	} {
		if got := unescapeMountPath(tc.in); got != tc.want {
			t.Errorf("unescapeMountPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
