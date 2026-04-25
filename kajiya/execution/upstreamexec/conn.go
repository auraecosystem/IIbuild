// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package upstreamexec

import (
	"crypto/tls"
	"fmt"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/credentials/oauth"
)

// maxCallMsgSize is the gRPC message size limit used for both send and recv.
// REAPI BatchReadBlobs/BatchUpdateBlobs responses can exceed the 4 MiB default,
// and large ActionResults pile up `output_directories` faster than expected.
// 16 MiB matches what RBE clients (Bazel, Siso) typically allow.
const maxCallMsgSize = 16 * 1024 * 1024

// serviceConfig enables round_robin load balancing across all addresses the
// DNS resolver returns for the upstream endpoint. RBE's frontend resolves to
// 8-9 GFE VIPs; without round_robin, gRPC's default pick_first picks one and
// every RPC pins to the same VIP, leaving 7-8 GFEs idle. See
// https://chromium-review.googlesource.com/c/build/+/7771268 for measurements
// from Siso (where this turned a 284s single-IP tail into 124s mean wall).
const serviceConfig = `{"loadBalancingConfig":[{"round_robin":{}}]}`

// Dial constructs a gRPC connection to an upstream REAPI service.
//
// If insecureMode is true, no transport security or per-RPC credentials are
// applied; this is intended only for tests where the upstream is another
// in-process Kajiya. Otherwise the connection uses TLS and obtains OAuth2
// access tokens from `luci-auth` per call.
func Dial(endpoint string, insecureMode bool) (*grpc.ClientConn, error) {
	opts := []grpc.DialOption{
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(maxCallMsgSize),
			grpc.MaxCallSendMsgSize(maxCallMsgSize),
		),
	}

	if insecureMode {
		opts = append(opts, grpc.WithTransportCredentials(insecure.NewCredentials()))
	} else {
		// System root CAs are the right default for talking to RBE; an empty
		// tls.Config picks them up automatically.
		opts = append(opts, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{})))

		ts, err := newLuciAuthTokenSource()
		if err != nil {
			return nil, fmt.Errorf("upstreamexec.Dial: %w", err)
		}
		opts = append(opts, grpc.WithPerRPCCredentials(oauth.TokenSource{TokenSource: ts}))

		// round_robin only fans out subchannels when the resolver returns
		// multiple addresses, so apply this only to real upstream dials (the
		// insecure/bufconn test path uses its own scheme).
		opts = append(opts, grpc.WithDefaultServiceConfig(serviceConfig))
	}

	// Force the DNS resolver so round_robin sees every GFE VIP. grpc.NewClient
	// already defaults to "dns", but being explicit insulates us from any
	// future default change and matches what Siso does.
	target := endpoint
	if !strings.Contains(target, "://") {
		target = "dns:///" + target
	}

	conn, err := grpc.NewClient(target, opts...)
	if err != nil {
		return nil, fmt.Errorf("upstreamexec.Dial: failed to dial %q: %w", endpoint, err)
	}
	return conn, nil
}
