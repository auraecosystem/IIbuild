// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build !linux

package cgroup

import "context"

type sessionImpl struct{}

type stepImpl struct{}

func newSessionImpl(_ context.Context) (*sessionImpl, error) {
	return nil, ErrUnavailable
}

// These methods are declared for compile-time completeness; they are
// never reached at runtime because NewSession fails on non-Linux and
// the wrappers in cgroup.go nil-check before dispatching.

func (*sessionImpl) newStep() (*stepImpl, error) { return nil, ErrUnavailable }
func (*sessionImpl) close() error                { return nil }

func (*stepImpl) fd() int              { return -1 }
func (*stepImpl) peak() (int64, error) { return 0, ErrUnavailable }
func (*stepImpl) close() error         { return nil }
