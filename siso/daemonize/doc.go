// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package daemonize provides functionality to run a Go application as a daemon,
// improving startup time for subsequent invocations by keeping the process alive
// in the background.
//
// The design for daemonize is not yet approved, but as it is self-contained
// and easily toggled, I'll start submitting code and delete it later if we
// decide not to go ahead with it.
//
// Related documents:
// Design doc: https://docs.google.com/document/d/19rmsgbM1fRxfrERq8TmkKxOXPiQvaWfJ1mtKkjDCjaA/edit?usp=sharing
// Flowchart: https://lucid.app/lucidchart/ac883735-dd68-457b-8a8a-a19210f83ef3/edit?invitationId=inv_99cb8cf8-f21a-4115-8c08-23e119617503
package daemonize