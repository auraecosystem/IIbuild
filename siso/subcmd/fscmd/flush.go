// Copyright 2024 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package fscmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/subcommands"
	"golang.org/x/sync/errgroup"

	"go.chromium.org/build/siso/auth/cred"
	"go.chromium.org/build/siso/build/ninjabuild"
	"go.chromium.org/build/siso/hashfs"
	pb "go.chromium.org/build/siso/hashfs/proto"
	"go.chromium.org/build/siso/reapi"
	"go.chromium.org/build/siso/reapi/digest"
	"go.chromium.org/build/siso/runtimex"
	"go.chromium.org/build/siso/signals"
	"go.chromium.org/build/siso/sync/lockfile"
	"go.chromium.org/build/siso/sync/semaphore"
)

const flushUsage = `flush recorded files to the disk.

 $ siso fs flush [-project <projectID>] [-reapi_instance <instance>] -C <dir> [<files>...]
 $ siso fs flush [-project <projectID>] [-reapi_instance <instance>] -C <dir> -file_list <file>

It will fetch the specified files recorded in .siso_fs_state.
`

func (*flushCommand) Name() string {
	return "flush"
}

func (*flushCommand) Synopsis() string {
	return "flush recorded files to the disk"
}

func (*flushCommand) Usage() string {
	return flushUsage
}

type flushCommand struct {
	Flags        *flag.FlagSet
	authOpts     cred.Options
	ninjaDir     ninjabuild.DirFlag
	stateFile    string
	projectID    string
	reopt        *reapi.Option
	force        bool
	recursive    bool
	fileListPath string

	eg   errgroup.Group
	sema *semaphore.Semaphore
}

func (c *flushCommand) SetFlags(flagSet *flag.FlagSet) {
	c.ninjaDir.RegisterFlags(flagSet)
	flagSet.StringVar(&c.stateFile, "fs_state", stateFile, "fs_state filename")
	flagSet.StringVar(&c.projectID, "project", os.Getenv("SISO_PROJECT"), "cloud project ID. can be set by $SISO_PROJECT")
	c.reopt = new(reapi.Option)
	c.reopt.RegisterFlags(flagSet, reapi.Envs("REAPI"))
	flagSet.BoolVar(&c.force, "f", false, "force to fetch")
	flagSet.BoolVar(&c.recursive, "recursive", true, "flush recursively")
	flagSet.StringVar(&c.fileListPath, "file_list", "", "path to a file containing a list of files to flush, one per line")
}

func (c *flushCommand) Execute(ctx context.Context, flagSet *flag.FlagSet, _ ...any) subcommands.ExitStatus {
	c.sema = semaphore.New("flush", runtimex.NumCPU())
	c.Flags = flagSet
	err := c.run(ctx)
	if err != nil {
		switch {
		case errors.Is(err, flag.ErrHelp):
			fmt.Fprintf(os.Stderr, "%v\n%s\n", err, flushUsage)
			return subcommands.ExitUsageError
		default:
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			return subcommands.ExitFailure
		}
	}
	return subcommands.ExitSuccess
}

func (c *flushCommand) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer signals.HandleInterrupt(ctx, cancel)()

	if c.Flags.NArg() == 0 && c.fileListPath == "" {
		return fmt.Errorf("no files to flush: %w", flag.ErrHelp)
	}
	if c.Flags.NArg() != 0 && c.fileListPath != "" {
		return fmt.Errorf("can not use file arguments and -file_list at the same time")
	}
	var fnames []string
	if c.Flags.NArg() > 0 {
		fnames = c.Flags.Args()
	} else {
		fileList, err := os.ReadFile(c.fileListPath)
		if err != nil {
			return fmt.Errorf("failed to read %q: %w", c.fileListPath, err)
		}
		fnames = strings.Split(string(fileList), "\n")
	}

	c.reopt.UpdateProjectID(c.projectID)
	err := c.reopt.CheckValid()
	if err != nil {
		return fmt.Errorf("reapi option is invalid: %w", err)
	}
	var credential cred.Cred
	if c.reopt.NeedCred() {
		credential, err = cred.New(ctx, c.reopt.ServiceURI(), c.authOpts)
		if err != nil {
			return err
		}
	}
	client, err := reapi.New(ctx, credential, *c.reopt)
	if err != nil {
		return err
	}
	defer client.Close()
	cacheStore := client.CacheStore()

	_, execRoot, dir, err := ninjabuild.InitDir(ctx, c.ninjaDir)
	if err != nil {
		return fmt.Errorf("failed to init dir %s: %w", c.ninjaDir, err)
	}
	wd := filepath.Join(execRoot, dir)
	st, err := hashfs.Load(ctx, hashfs.Option{StateFile: c.stateFile})
	if err != nil {
		return fmt.Errorf("failed to load %s: %w", c.stateFile, err)
	}
	stm := hashfs.StateMap(st)

	for _, fname := range fnames {
		fmt.Printf("%s ...", fname)
		_ = os.Stdout.Sync() // to print not ended by newline immediately.

		fullpath := filepath.ToSlash(filepath.Join(wd, fname))
		ent, ok := stm[fullpath]
		var isDir bool
		if !ok {
			fi, err := os.Lstat(fullpath)
			isDir = err == nil && fi.IsDir()
		} else {
			isDir = isDirEnt(ent)
		}
		if isDir {
			// directory
			if !c.recursive {
				fmt.Printf("dir\n")
				continue
			}
			children := childEntries(stm, fullpath)
			fmt.Printf("dir - expands %d\n", len(children))
			for _, ent := range children {
				fname, err := filepath.Rel(wd, ent.Name)
				if err != nil {
					fname = ent.Name
				}
				fname = filepath.ToSlash(fname)
				fmt.Printf("%s ...", fname)
				_ = os.Stdout.Sync()
				err = c.flushEntry(ctx, cacheStore, fname, ent)
				if err != nil {
					eerr := c.eg.Wait()
					if eerr != nil {
						fmt.Fprintf(os.Stderr, "Error: %v\n", eerr)
					}
					return err
				}
			}
			continue
		}
		if !ok {
			fmt.Printf("not found\n")
			continue
		}
		err = c.flushEntry(ctx, cacheStore, fname, ent)
		if err != nil {
			eerr := c.eg.Wait()
			if eerr != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", eerr)
			}
			return err
		}
	}
	return c.eg.Wait()
}

func isDirEnt(ent *pb.Entry) bool {
	return toDigest(ent.Digest).IsZero() && ent.Target == ""
}

// childEntries returns entries from stm that exists under fullpath.
// We only need hashfs's entry since if file already exists locally,
// flush need nothing to do.
// Note that `siso isolate` need to collect local files to send isolate server,
// so should use hashfs Walk to collect files.
func childEntries(stm map[string]*pb.Entry, fullpath string) []*pb.Entry {
	var fnames []string
	for k := range stm {
		fnames = append(fnames, k)
	}
	sort.Strings(fnames)
	var children []*pb.Entry
	for _, fname := range fnames {
		ent := stm[fname]
		rel, err := filepath.Rel(fullpath, ent.Name)
		if err != nil {
			continue
		}
		if !filepath.IsLocal(rel) {
			continue
		}
		if isDirEnt(ent) {
			continue
		}
		children = append(children, ent)
	}
	return children
}

func (c *flushCommand) flushEntry(ctx context.Context, cacheStore reapi.CacheStore, fname string, ent *pb.Entry) error {
	res, err := c.checkEntry(ent)
	if err != nil {
		return err
	}
	switch res {
	case needFetch:
	case alreadyExist:
		// disk is same.
		fmt.Printf("exists\n")
		return nil
	case symlinkEntry:
		fmt.Printf("symlink\n")
		return nil
	case localGenerated:
		fmt.Printf("local generated\n")
		return nil
	}
	d := toDigest(ent.Digest)
	fmt.Printf("file %s %s\n", fname, d)
	c.eg.Go(func() error {
		return c.sema.Do(ctx, func(ctx context.Context) (retErr error) {
			waited, done, err := c.lockFile(ctx, fname, ent.Name)
			if err != nil {
				return err
			}
			defer done(&retErr)
			if waited {
				res, err := c.checkEntry(ent)
				if err != nil || res != needFetch {
					return err
				}
			}
			err = c.flushFile(ctx, cacheStore, fname, d, ent)
			if err != nil {
				return fmt.Errorf("flush err: %w", err)
			}
			return nil
		})
	})
	return nil
}

type checkResult int

const (
	needFetch checkResult = iota
	alreadyExist
	symlinkEntry
	localGenerated
)

func (c *flushCommand) checkEntry(ent *pb.Entry) (checkResult, error) {
	// TODO: check digest?
	mtime := time.Unix(0, ent.GetId().GetModTime())
	fi, err := os.Lstat(ent.Name)
	if !c.force && err == nil {
		if fi.ModTime().Equal(mtime) {
			return alreadyExist, nil
		}
		if fi.ModTime().After(mtime) {
			// disk is newer than state.
			return needFetch, fmt.Errorf("disk is newer than state: disk=%s state=%s. use '-f' to force update", fi.ModTime(), mtime)
		}
	}
	// force, or no disk, or disk is older than state.
	if ent.Target != "" {
		err := os.Symlink(ent.Target, ent.Name)
		if err != nil {
			fmt.Printf("%v\n", err)
		}
		return symlinkEntry, nil
	}
	action := toDigest(ent.Action)
	if action.IsZero() {
		// no remote action
		return localGenerated, nil
	}
	return needFetch, nil

}

func (c *flushCommand) lockFile(ctx context.Context, fname, entName string) (bool, func(*error), error) {
	started := time.Now()
	lockfname := filepath.Join(filepath.Dir(entName), "."+filepath.Base(entName)+".lock")
	lock, err := lockfile.New(lockfname)
	if err != nil {
		return false, nil, err
	}
	wait := false
	for {
		err := lock.Lock()
		alreadyLocked := &lockfile.ErrAlreadyLocked{}
		if errors.As(err, &alreadyLocked) {
			if !wait {
				fmt.Printf("wait for %s\n", fname)
				wait = true
			}
			select {
			case <-ctx.Done():
				return wait, nil, context.Cause(ctx)
			case <-time.After(500 * time.Millisecond):
			}
			continue
		} else if err != nil {
			return wait, nil, err
		}
		break
	}
	if wait {
		fmt.Printf("wait for %s finished %s\n", fname, time.Since(started))
	}
	return wait, func(errp *error) {
		err := lock.Unlock()
		if errp != nil && *errp == nil {
			*errp = err
		}
		err = lock.Close()
		if errp != nil && *errp == nil {
			*errp = err
		}
	}, nil
}

func (c *flushCommand) flushFile(ctx context.Context, cacheStore reapi.CacheStore, fname string, d digest.Digest, ent *pb.Entry) (retErr error) {
	started := time.Now()
	tmpname := filepath.Join(filepath.Dir(fname), "."+filepath.Base(fname)+".tmp")
	w, err := os.Create(tmpname)
	if err != nil {
		return err
	}
	defer func() {
		if w != nil && retErr == nil {
			_ = os.Remove(tmpname)
		}
	}()
	_ = os.Remove(fname)
	src := cacheStore.Source(ctx, d, fname)
	r, err := src.Open(ctx)
	if err != nil {
		_ = w.Close()
		return err
	}
	defer r.Close()
	_, err = io.Copy(w, r)
	if err != nil {
		_ = w.Close()
		return err
	}
	err = w.Close()
	if err != nil {
		return err
	}
	err = os.Rename(tmpname, fname)
	if err != nil {
		return err
	}
	w = nil
	if ent.IsExecutable {
		err = os.Chmod(fname, 0755)
		if err != nil {
			_ = os.Remove(fname)
			return err
		}
	}
	err = os.Chtimes(fname, time.Time{}, time.Unix(0, ent.Id.ModTime))
	if err != nil {
		_ = os.Remove(fname)
		return err
	}
	fmt.Printf("%s ... file %s %s\n", fname, d, time.Since(started))
	return nil
}

func toDigest(d *pb.Digest) digest.Digest {
	if d == nil {
		return digest.Digest{}
	}
	return digest.Digest{
		Hash:      d.Hash,
		SizeBytes: d.SizeBytes,
	}
}
