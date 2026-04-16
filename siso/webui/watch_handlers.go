// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package webui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"go.chromium.org/build/siso/build"
)

func (s *WebuiServer) handleOutdirWatch(w http.ResponseWriter, r *http.Request) {
	tmpl, err := s.loadView("_watch.html")
	if err != nil {
		s.renderBuildViewError(http.StatusInternalServerError, fmt.Sprintf("failed to load view: %s", err), w, r)
		return
	}

	outdirInfo, err := s.getOutdirForRequest(r)
	if err != nil {
		s.renderBuildViewError(http.StatusInternalServerError, fmt.Sprintf("failed to get outdir: %v", err), w, r)
		return
	}

	portFile := filepath.Join(outdirInfo.path, ".siso_port")
	portData, err := os.ReadFile(portFile)
	var activeSteps []build.ActiveStepInfo
	var watchErr string

	if err != nil {
		watchErr = "No active build detected (could not read .siso_port)"
	} else {
		addr := string(bytes.TrimSpace(portData))
		resp, err := http.Get(fmt.Sprintf("http://%s/api/active_steps", addr))
		if err != nil {
			watchErr = fmt.Sprintf("Failed to connect to statusz server: %v", err)
		} else {
			defer resp.Body.Close()
			err = json.NewDecoder(resp.Body).Decode(&activeSteps)
			if err != nil {
				watchErr = fmt.Sprintf("Failed to decode active steps: %v", err)
			}
		}
	}

	data := map[string]any{
		"activeSteps": activeSteps,
		"watchErr":    watchErr,
		"outsub":      outdirInfo.outSub,
	}

	err = s.renderBuildView(w, r, tmpl, data)
	if err != nil {
		s.renderBuildViewError(http.StatusInternalServerError, fmt.Sprintf("failed to render view: %v", err), w, r)
	}
}

// StartWatchPoller starts a background goroutine to poll the Statusz server
// for all active outdirs and broadcast updates via SSE.
func (s *WebuiServer) StartWatchPoller() {
	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			s.metricsMu.Lock()
			type targetInfo struct {
				path   string
				outSub string
			}
			var targets []targetInfo
			for path, info := range s.outdirMetrics {
				targets = append(targets, targetInfo{path: path, outSub: info.outSub})
			}
			s.metricsMu.Unlock()

			for _, target := range targets {
				portFile := filepath.Join(target.path, ".siso_port")
				portData, err := os.ReadFile(portFile)
				if err != nil {
					continue // No active build
				}
				addr := string(bytes.TrimSpace(portData))
				resp, err := http.Get(fmt.Sprintf("http://%s/api/active_steps", addr))
				if err != nil {
					continue
				}
				var activeSteps []build.ActiveStepInfo
				err = json.NewDecoder(resp.Body).Decode(&activeSteps)
				resp.Body.Close()
				if err != nil {
					continue
				}

				// Render HTML snippet for the table body
				b := new(bytes.Buffer)
				limit := 100
				count := len(activeSteps)
				if count > limit {
					fmt.Fprintf(b, "<tr><td colspan=\"4\" style=\"font-weight: bold; padding: 8px; background-color: var(--md-sys-color-surface-variant);\">Showing top %d out of %d active tasks</td></tr>", limit, count)
					activeSteps = activeSteps[:limit]
				} else if count > 0 {
					fmt.Fprintf(b, "<tr><td colspan=\"4\" style=\"font-weight: bold; padding: 8px; background-color: var(--md-sys-color-surface-variant);\">Showing all %d active tasks</td></tr>", count)
				}
				for _, step := range activeSteps {
					fmt.Fprintf(b, "<tr><td>%s</td><td>%s</td><td>%s</td><td>%s</td></tr>",
						step.ID, step.Dur, step.Phase, step.Desc)
				}
				if count == 0 {
					fmt.Fprintf(b, "<tr><td colspan=\"4\" style=\"text-align: center; padding: 20px;\">No active tasks</td></tr>")
				}

				// Send to SSE
				eventName := fmt.Sprintf("watch_activesteps_%s", target.outSub)
				s.sseServer.messages <- sseMessage{eventName, b.String()}
			}
		}
	}()
}
