// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package cartfsutil

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	log "github.com/golang/glog"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"go.chromium.org/build/siso/o11y/clog"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/reapi/merkletree"
	cartfspb "go.chromium.org/build/siso/toolsupport/cartfsutil/proto/server"
)

// Client is cartfs client.
type Client struct {
	dir    string
	conn   *grpc.ClientConn
	client cartfspb.CartfsClient
}

// New creates new cartfs client mounted at dir.
func New(ctx context.Context, endpoint string) (*Client, error) {
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		clog.Warningf(ctx, "cartfs: failed to dial to cartfs server %s: %v", endpoint, err)
		return nil, err
	}
	clog.Infof(ctx, "cartfs connected to %s", endpoint)
	client := cartfspb.NewCartfsClient(conn)
	resp, err := client.GetState(ctx, &cartfspb.GetStateRequest{})
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to get cartfs state: %w", err)
	}
	clog.Infof(ctx, "cartfs state: %v", resp)
	c := &Client{
		dir:    resp.MountPoint,
		conn:   conn,
		client: client,
	}
	return c, nil
}

// Close closes connection to cartfs server.
func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	conn := c.conn
	c.conn = nil
	return conn.Close()
}

// Registration is a registration for a file.
type Registration struct {
	Entry   merkletree.Entry
	Urgency cartfspb.ContentPullUrgency
	Err     error
}

// RegisterFiles registers entries at dir.
func (c *Client) RegisterFiles(ctx context.Context, dir string, entries []*Registration) error {
	if c == nil || c.conn == nil || c.client == nil {
		return errors.ErrUnsupported
	}
	m := make(map[string]*Registration)
	req := &cartfspb.RegisterFilesRequest{}
	// limit the number of files in a request?
	for _, ent := range entries {
		if ent == nil {
			continue
		}
		fullpath := filepath.Join(dir, ent.Entry.Name)
		relpath, err := filepath.Rel(c.dir, fullpath)
		if log.V(1) {
			clog.Infof(ctx, "cartfs entry %q %q -> %q: %v", dir, ent.Entry.Name, relpath, err)
		}
		if err != nil {
			clog.Warningf(ctx, "cartfs: out of dir: %s", ent.Entry.Name)
			continue
		}
		if !filepath.IsLocal(relpath) {
			clog.Warningf(ctx, "cartfs: out of dir: %s", ent.Entry.Name)
			continue
		}
		relpath = filepath.ToSlash(relpath)
		m[relpath] = ent
		d := ent.Entry.Data.Digest()
		urgency := ent.Urgency
		if urgency == cartfspb.ContentPullUrgency_CONTENT_PULL_URGENCY_UNSPECIFIED {
			urgency = cartfspb.ContentPullUrgency_CONTENT_PULL_URGENCY_ON_ACCESS
		}
		req.Registrations = append(req.Registrations, &cartfspb.FileRegistrationInfo{
			Path:         relpath,
			Hash:         d.Hash,
			Size:         uint64(d.SizeBytes),
			Urgency:      urgency,
			IsExecutable: ent.Entry.IsExecutable,
		})
	}
	resp, err := c.client.RegisterFiles(ctx, req)
	if err != nil {
		for _, ent := range m {
			ent.Err = err
		}
		return fmt.Errorf("cartfs register: %w", err)
	}
	for _, rerr := range resp.Errors {
		ent := m[rerr.Path]
		if ent != nil {
			ent.Err = fmt.Errorf("cartfs register failed: %s", rerr.ErrorMessage)
		}
	}
	return nil
}

type TapSessionError struct {
	Message string
}

func (e *TapSessionError) Error() string {
	return e.Message
}

type TapInfo struct {
	Pid          int
	ExitCode     int
	Rusage       *syscall.Rusage
	Timestamp    time.Time
	RunDuration  float64
	HashDuration float64
	Stdout       string
	Stderr       string
}

type DigestStat struct {
	Digest   digest.Digest
	Mode     fs.FileMode
}

type TapCmdResolvedResult struct {
	Reads   map[string]DigestStat
	Writes  map[string]DigestStat
	Deletes map[string]struct{}
	TapInfo
}

func NewTapCmdResolvedResult() *TapCmdResolvedResult {
	return &TapCmdResolvedResult{
		Reads:   make(map[string]DigestStat),
		Writes:  make(map[string]DigestStat),
		Deletes: make(map[string]struct{}),
	}
}

func (c *Client) TapResolved(ctx context.Context, cmd *exec.Cmd) (*TapCmdResolvedResult, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true

	var stdoutBuf, stderrBuf bytes.Buffer
	if cmd.Stdout == nil {
		cmd.Stdout = &stdoutBuf
	} else {
		cmd.Stdout = io.MultiWriter(cmd.Stdout, &stdoutBuf)
	}
	if cmd.Stderr == nil {
		cmd.Stderr = &stderrBuf
	} else {
		cmd.Stderr = io.MultiWriter(cmd.Stderr, &stderrBuf)
	}

	startTime := time.Now()

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	clog.Infof(ctx, "Command started for process group %d", cmd.Process.Pid)

	stream, err := c.client.StartTapSession(ctx, &cartfspb.StartTapSessionRequest{
		Target: &cartfspb.StartTapSessionRequest_ProcessGroupId{ProcessGroupId: int64(cmd.Process.Pid)},
	})
	if err != nil {
		return nil, err
	}

	clog.Infof(ctx, "Tap session stream started for process group %d", cmd.Process.Pid)

	result := NewTapCmdResolvedResult()
	done := make(chan struct{})
	var streamErr error

	// This goroutine reads the tap events from the stream and updates the result.
	go func() {
		defer close(done)

		// Keep track of file open events, to match with close events.
		openFiles := make(map[string][]DigestStat)
		for {
			batch, err := stream.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				streamErr = err
				break
			}
			for _, event := range batch.TapEvent {
				// Note that not all tap events will contain a digest, and that is ok.

				ds := DigestStat{
					Digest: digest.Digest{Hash: event.Hash, SizeBytes: int64(event.Size)},
					Mode: unixModeToFSMode(event.UnixFileMode),
				}
				switch event.Type {
				case cartfspb.TapEventType_TAP_MKDIR, cartfspb.TapEventType_TAP_SYMLINK, cartfspb.TapEventType_TAP_ATTR_CHANGE:
					if _, ok := result.Writes[event.Path]; !ok {
						result.Writes[event.Path] = ds
					}
				case cartfspb.TapEventType_TAP_RENAME:
					result.Deletes[event.SecondPath] = struct{}{}
					// If the SecondPath was in Writes, it should be removed from there.
					delete(result.Writes, event.SecondPath)
					result.Writes[event.Path] = ds
				case cartfspb.TapEventType_TAP_UNLINK:
					result.Deletes[event.Path] = struct{}{}
					// If the Path was in Writes, it should be removed from there.
					delete(result.Writes, event.Path)
				case cartfspb.TapEventType_TAP_STAT, cartfspb.TapEventType_TAP_SYMLINK_READ, cartfspb.TapEventType_TAP_READDIR:
					// If a file is stat'd, a symlink is read, or a directory is read, it's a read. If it's already been recorded as a write,
					// we don't need to record it as a read.
					_, inWrites := result.Writes[event.Path]
					_, inReads := result.Reads[event.Path]
					if !inWrites && !inReads {
						result.Reads[event.Path] = ds
					}
				case cartfspb.TapEventType_TAP_OPEN_READ, cartfspb.TapEventType_TAP_OPEN_WRITE, cartfspb.TapEventType_TAP_OPEN_RDWR:
					// Open events don't resolve into read/write events themselves, but we need to keep track
					// of them to match with close events.
					// Technically we should be able to resolve TAP_OPEN_READ into a read, and TAP_OPEN_WRITE
					// into a write, but we can't resolve TAP_OPEN_RDWR into a read or write.
					openFiles[event.Path] = append(openFiles[event.Path], ds)
				case cartfspb.TapEventType_TAP_CLOSE:
					stack, ok := openFiles[event.Path]
					if !ok || len(stack) == 0 {
						streamErr = &TapSessionError{
							Message: fmt.Sprintf("CLOSE event without preceding OPEN for path %s", event.Path),
						}
						break
					}
					openHS := stack[len(stack)-1]
					openFiles[event.Path] = stack[:len(stack)-1]
					if len(openFiles[event.Path]) == 0 {
						delete(openFiles, event.Path)
					}

					if openHS.Digest.Hash == ds.Digest.Hash && openHS.Digest.SizeBytes == ds.Digest.SizeBytes {
						_, inWrites := result.Writes[event.Path]
						_, inReads := result.Reads[event.Path]
						if !inWrites && !inReads {
							result.Reads[event.Path] = ds
						}
					} else {
						result.Writes[event.Path] = ds
					}
				}
				if streamErr != nil {
					break
				}
			}
			if streamErr != nil {
				break
			}
		}
		if streamErr == nil && len(openFiles) > 0 {
			var paths []string
			for path := range openFiles {
				paths = append(paths, path)
			}
			streamErr = &TapSessionError{
				Message: fmt.Sprintf("OPEN event without corresponding CLOSE for paths %v", paths),
			}
		}
	}()

	cmdErr := cmd.Wait()

	clog.Infof(ctx, "Command finished for process group %d", cmd.Process.Pid)

	_, finishErr := c.client.FinishTapSession(context.Background(), &cartfspb.FinishTapSessionRequest{
		Target: &cartfspb.FinishTapSessionRequest_ProcessGroupId{ProcessGroupId: int64(cmd.Process.Pid)},
	})

	<-done

	clog.Infof(ctx, "Tap session finished for process group %d", cmd.Process.Pid)

	// If the command exited successfully, check for errors from the tap session.
	// Command error takes precedence over tap session errors.
	if cmdErr == nil {
		if streamErr != nil {
			cmdErr = streamErr
		} else if finishErr != nil {
			cmdErr = finishErr
		}
	}

	if cmdErr != nil {
		return nil, cmdErr
	}

	var exitCode int
	var rusage *syscall.Rusage
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
		if sys, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
			rusage = sys
		}
	}

	result.TapInfo = TapInfo{
		Pid:         cmd.Process.Pid,
		ExitCode:    exitCode,
		Rusage:      rusage,
		Timestamp:   startTime,
		RunDuration: time.Since(startTime).Seconds(),
		Stdout:      stdoutBuf.String(),
		Stderr:      stderrBuf.String(),
	}

	return result, nil
}

func unixModeToFSMode(unixMode uint32) fs.FileMode {
	mode := fs.FileMode(unixMode & 0777)
	switch unixMode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		mode |= fs.ModeDir
	case syscall.S_IFLNK:
		mode |= fs.ModeSymlink
	case syscall.S_IFIFO:
		mode |= fs.ModeNamedPipe
	case syscall.S_IFSOCK:
		mode |= fs.ModeSocket
	case syscall.S_IFCHR:
		mode |= fs.ModeDevice | fs.ModeCharDevice
	case syscall.S_IFBLK:
		mode |= fs.ModeDevice
	}
	if unixMode&syscall.S_ISUID != 0 {
		mode |= fs.ModeSetuid
	}
	if unixMode&syscall.S_ISGID != 0 {
		mode |= fs.ModeSetgid
	}
	if unixMode&syscall.S_ISVTX != 0 {
		mode |= fs.ModeSticky
	}
	return mode
}
