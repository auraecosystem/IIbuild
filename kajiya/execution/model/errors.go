// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package model

import (
	"fmt"

	errpb "google.golang.org/genproto/googleapis/rpc/errdetails"
)

// OutputShapeViolationError reports that one or more outputs produced by an
// action did not match the shape declared on the Command (file vs directory
// vs symlink, or an unsupported special-file type). It carries the per-output
// violations as REAPI-shaped PreconditionFailure entries so the surrounding
// service can translate them into a FailedPrecondition gRPC status without
// losing detail. Mirrors the role blobstore.MissingBlobsError plays for
// missing-blob errors: a typed error produced by a lower layer, recognised
// and reformatted by the gRPC service boundary.
type OutputShapeViolationError struct {
	Violations []*errpb.PreconditionFailure_Violation
}

func (e *OutputShapeViolationError) Error() string {
	return fmt.Sprintf("output shape violations: %d", len(e.Violations))
}
