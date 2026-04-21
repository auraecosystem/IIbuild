// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build !linux

package cgroup

import "context"

// Session and Step are empty stubs on non-Linux platforms, so callers
// can reference *cgroup.Session / *cgroup.Step unconditionally.
// NewSession always returns ErrUnavailable here, so the stub methods
// on a returned *Session (always nil) are never reached at runtime;
// they exist only to satisfy the compile-time method set.

type Session struct{}

type Step struct{}

func NewSession(_ context.Context) (*Session, error) { return nil, ErrUnavailable }

func (*Session) NewStep() (*Step, error) { return nil, ErrUnavailable }
func (*Session) Close() error            { return nil }

func (*Step) FD() int              { return -1 }
func (*Step) Peak() (int64, error) { return 0, ErrUnavailable }
func (*Step) Close() error         { return nil }
