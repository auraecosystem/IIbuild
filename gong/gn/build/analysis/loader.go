// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"errors"
	"fmt"
	"runtime"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

// ErrToolchainNotReady is returned when attempted load into non-ready toolchain.
var ErrToolchainNotReady = errors.New("toolchain not ready")

// Loader manages execution of the different build files. It receives
// requests when new references are found, and also manages loading the
// build config files.
type Loader struct {
	buildSettings    *environment.BuildSettings
	inputFileManager *fs.InputFileManager

	// BuildFileExtension is the additional extension for build files in this build.
	// The resulting file name will be "BUILD.<extension>.gn".
	BuildFileExtension string

	// Set of build files that have already been requested for load.
	seen map[loadID]struct{}

	// Metadata for each toolchain.
	toolchains map[environment.Label]*toolchainRecord

	// Label for the default toolchain.
	defaultToolchain environment.Label

	// Callback to retrieve toolchain args for a resolved toolchain.
	// Returns false if the toolchain is not yet fully defined and resolved.
	ToolchainArgsFetcher func(environment.Label) (*resolve.ScopeValue, bool)
}

// DefaultToolchain returns the label for the default toolchain.
func (l *Loader) DefaultToolchain() environment.Label {
	return l.defaultToolchain
}

// loadID represents a tuple of a file and toolchain label for tracking loaded files.
type loadID struct {
	file      fs.SourceFile
	toolchain environment.Label
}

type toolchainRecord struct {
	settings *Settings
	// Whether the global build config has been loaded for this toolchain instance.
	// Once the build config is loaded, we can start loading other files.
	configLoaded bool
}

func newToolchainRecord(loader *Loader, label environment.Label) *toolchainRecord {
	// The default toolchain label can be empty for the first time the default
	// toolchain is loaded, since we don't know it yet. This will be fixed up
	// later. It should be valid in all other cases.
	settings := NewSettings(loader.buildSettings, NewImportManager(loader.inputFileManager))
	settings.toolchainLabel = label
	return &toolchainRecord{
		settings:     settings,
		configLoaded: false,
	}
}

// MakeLoader creates a loader.
func MakeLoader(buildSettings *environment.BuildSettings, inputFileManager *fs.InputFileManager) Loader {
	return Loader{
		buildSettings:    buildSettings,
		inputFileManager: inputFileManager,
		seen:             make(map[loadID]struct{}),
		toolchains:       make(map[environment.Label]*toolchainRecord),
	}
}

// BuildFileForLabel returns the build file that the given label references.
func (l *Loader) BuildFileForLabel(label environment.Label) (fs.SourceFile, error) {
	return fs.MakeSourceFile(label.Dir.Path() + "BUILD" + l.BuildFileExtension + ".gn")
}

// Load attempts to load and execute a buildfile, noting down where the load came from.
// If intoToolchain is the zero value, the default toolchain will be used.
//
// For initial prototyping purposes, this will run synchronously and will not be threadsafe.
func (l *Loader) Load(file fs.SourceFile, origin syntax.LocationRange, intoToolchain environment.Label) ([]graph.Item, error) {
	if intoToolchain == (environment.Label{}) {
		intoToolchain = l.defaultToolchain
	}

	loadID := loadID{
		file:      file,
		toolchain: intoToolchain,
	}
	if _, ok := l.seen[loadID]; ok {
		// Already seen, so this file was already loaded or scheduled for load.
		return nil, nil
	}

	record, ok := l.toolchains[intoToolchain]
	if !ok {
		record = newToolchainRecord(l, intoToolchain)
		l.toolchains[intoToolchain] = record
	}

	if !record.configLoaded {
		if intoToolchain == (environment.Label{}) {
			l.seen[loadID] = struct{}{}
			if err := l.loadBuildConfig(record.settings, nil); err != nil {
				delete(l.seen, loadID)
				return nil, err
			}
			newLabel := l.defaultToolchain
			delete(l.toolchains, intoToolchain)
			record.settings.toolchainLabel = newLabel
			l.toolchains[newLabel] = record
			record.configLoaded = true
		} else {
			if l.ToolchainArgsFetcher != nil {
				args, ready := l.ToolchainArgsFetcher(intoToolchain)
				if !ready {
					return nil, ErrToolchainNotReady
				}
				if err := l.loadBuildConfig(record.settings, args); err != nil {
					return nil, err
				}
				record.configLoaded = true
			} else {
				if err := l.loadBuildConfig(record.settings, nil); err != nil {
					return nil, err
				}
				record.configLoaded = true
			}
		}
	}

	if !record.configLoaded {
		return nil, ErrToolchainNotReady
	}
	l.seen[loadID] = struct{}{}
	return l.loadFile(file, record.settings)
}

// loadBuildConfig loads the build config for the provided toolchain settings object.
func (l *Loader) loadBuildConfig(settings *Settings, toolchainArgs *resolve.ScopeValue) error {
	baseContext, err := contextFromScope(settings.baseConfig)
	if err != nil {
		return err
	}

	baseContext.processingBuildConfig = true
	defer func() {
		baseContext.processingBuildConfig = false
	}()

	// If the default toolchain label is unknown, the default toolchain is being processed.
	// Set the receiver to populate it.
	// (It can be called an unlimited number of times, the last call wins.)
	if l.defaultToolchain == (environment.Label{}) {
		baseContext.defaultToolchainReceiver = func(toolchainLabel environment.Label) {
			l.defaultToolchain = toolchainLabel
		}
	}

	// TODO: run the load asynchronously in the background.
	root, err := l.inputFileManager.LoadFile(syntax.LocationRange{}, l.buildSettings, l.buildSettings.BuildConfigFile)
	if err != nil {
		return fmt.Errorf("failed to load buildconfig: %w", err)
	}

	// Define toolchain variables.
	settings.baseConfig.SetValue("current_toolchain", resolve.NewOriginlessStringValue(settings.toolchainLabel.UserVisibleString(false)), nil)
	settings.baseConfig.SetValue("default_toolchain", resolve.NewOriginlessStringValue(l.defaultToolchain.UserVisibleString(false)), nil)
	// Set host OS/CPU and toolchain.
	var hostOS, hostCPU string
	switch os := runtime.GOOS; os {
	case "windows":
		hostOS = "win"
	case "linux":
		hostOS = "linux"
	case "darwin":
		hostOS = "mac"
	default:
		return fmt.Errorf("OS not handled. (%q)", os)
	}
	switch arch := runtime.GOARCH; arch {
	case "amd64":
		hostCPU = "x64"
	case "arm64":
		hostCPU = "arm64"
	default:
		return fmt.Errorf("OS architecture not handled. (%q)", arch)
	}

	settings.baseConfig.SetValue("host_os", resolve.NewOriginlessStringValue(hostOS), nil)
	settings.baseConfig.SetValue("host_cpu", resolve.NewOriginlessStringValue(hostCPU), nil)

	// In Chromium Mac builds, host_toolchain is typically clang_$host_cpu.
	var hostToolchain string
	switch hostOS {
	case "mac":
		hostToolchain = "//build/toolchain/mac:clang_" + hostCPU
	case "linux":
		hostToolchain = "//build/toolchain/linux:clang_" + hostCPU
	case "win":
		hostToolchain = "//build/toolchain/win:win_clang_" + hostCPU
	}
	settings.baseConfig.SetValue("host_toolchain", resolve.NewOriginlessStringValue(hostToolchain), nil)
	// Default target/current OS/CPU to host.
	settings.baseConfig.SetValue("target_os", resolve.NewOriginlessStringValue(hostOS), nil)
	settings.baseConfig.SetValue("target_cpu", resolve.NewOriginlessStringValue(hostCPU), nil)
	// current_os and current_cpu should track target_os/cpu in the default toolchain.
	settings.baseConfig.SetValue("current_os", resolve.NewOriginlessStringValue(hostOS), nil)
	settings.baseConfig.SetValue("current_cpu", resolve.NewOriginlessStringValue(hostCPU), nil)

	// Mac benchmarks rely on these to enable extensions and other features.
	isMac := hostOS == "mac"
	settings.baseConfig.SetValue("is_mac", resolve.NewOriginlessBooleanValue(isMac), nil)
	settings.baseConfig.SetValue("is_linux", resolve.NewOriginlessBooleanValue(hostOS == "linux"), nil)
	settings.baseConfig.SetValue("is_win", resolve.NewOriginlessBooleanValue(hostOS == "win"), nil)
	settings.baseConfig.SetValue("is_apple", resolve.NewOriginlessBooleanValue(isMac), nil)
	settings.baseConfig.SetValue("is_ios", resolve.NewOriginlessBooleanValue(false), nil)
	settings.baseConfig.SetValue("is_android", resolve.NewOriginlessBooleanValue(false), nil)
	settings.baseConfig.SetValue("is_fuchsia", resolve.NewOriginlessBooleanValue(false), nil)
	settings.baseConfig.SetValue("is_castos", resolve.NewOriginlessBooleanValue(false), nil)

	// NACL and Chromium-specific flags.
	settings.baseConfig.SetValue("enable_nacl", resolve.NewOriginlessBooleanValue(true), nil)
	settings.baseConfig.SetValue("build_with_chromium", resolve.NewOriginlessBooleanValue(true), nil)
	settings.baseConfig.SetValue("is_clang", resolve.NewOriginlessBooleanValue(true), nil)
	settings.baseConfig.SetValue("is_debug", resolve.NewOriginlessBooleanValue(true), nil)
	settings.baseConfig.SetValue("is_component_build", resolve.NewOriginlessBooleanValue(true), nil)
	settings.baseConfig.SetValue("use_aura", resolve.NewOriginlessBooleanValue(true), nil)
	settings.baseConfig.SetValue("is_chrome_branded", resolve.NewOriginlessBooleanValue(false), nil)
	settings.baseConfig.SetValue("crashpad_dependencies", resolve.NewOriginlessStringValue("chromium"), nil)
	settings.baseConfig.SetValue("crashpad_is_in_chromium", resolve.NewOriginlessBooleanValue(true), nil)
	settings.baseConfig.SetValue("angle_root", resolve.NewOriginlessStringValue("//third_party/angle"), nil)
	settings.baseConfig.SetValue("angle_has_build", resolve.NewOriginlessBooleanValue(true), nil)
	settings.baseConfig.SetValue("angle_vulkan_headers_dir", resolve.NewOriginlessStringValue("//third_party/vulkan-headers/src"), nil)
	settings.baseConfig.SetValue("angle_vulkan_loader_dir", resolve.NewOriginlessStringValue("//third_party/vulkan-loader/src"), nil)
	settings.baseConfig.SetValue("angle_vulkan_tools_dir", resolve.NewOriginlessStringValue("//third_party/vulkan-tools/src"), nil)
	settings.baseConfig.SetValue("angle_vulkan_validation_layers_dir", resolve.NewOriginlessStringValue("//third_party/vulkan-validation-layers/src"), nil)
	settings.baseConfig.SetValue("angle_spirv_headers_dir", resolve.NewOriginlessStringValue("//third_party/spirv-headers/src"), nil)
	settings.baseConfig.SetValue("angle_spirv_tools_dir", resolve.NewOriginlessStringValue("//third_party/spirv-tools/src"), nil)
	settings.baseConfig.SetValue("vma_vulkan_headers_dir", resolve.NewOriginlessStringValue("//third_party/vulkan-headers/src"), nil)

	// Initialize default_toolchain correctly.
	settings.baseConfig.SetValue("default_toolchain", resolve.NewOriginlessStringValue(hostToolchain), nil)
	if settings.toolchainLabel == (environment.Label{}) {
		settings.baseConfig.SetValue("current_toolchain", resolve.NewOriginlessStringValue(hostToolchain), nil)
	}
	settings.baseConfig.SetValue("current_cpu", resolve.NewOriginlessStringValue(hostCPU), nil)
	settings.baseConfig.SetValue("current_os", resolve.NewOriginlessStringValue(hostOS), nil)

	if toolchainArgs != nil {
		settings.ToolchainArgs = make(map[string]resolve.Value)
		for k, v := range toolchainArgs.Values() {
			settings.ToolchainArgs[k] = v
			settings.baseConfig.SetValue(k, v, nil)
		}
	}

	_, err = resolve.ExecuteNode(root, settings.baseConfig)
	if err != nil {
		return fmt.Errorf("failed to execute buildconfig: %w", err)
	}

	if baseContext.defaultToolchainReceiver != nil {
		// The default toolchain must have been set in the default build config file.
		if l.defaultToolchain == (environment.Label{}) {
			return environment.BuildConfigError{
				Msg: "The default build config file did not call set_default_toolchain()",
				Help: `If you don't call this, I can't figure out what toolchain to use
for all of this code.`,
			}
		}
		settings.toolchainLabel = l.defaultToolchain
		l.buildSettings.DefaultToolchain = l.defaultToolchain
		settings.baseConfig.SetValue("current_toolchain", resolve.NewOriginlessStringValue(settings.toolchainLabel.UserVisibleString(false)), nil)
		settings.baseConfig.SetValue("default_toolchain", resolve.NewOriginlessStringValue(l.defaultToolchain.UserVisibleString(false)), nil)

		// Alias any files that were loaded with the zero toolchain to the newly discovered default toolchain.
		for id := range l.seen {
			if id.toolchain == (environment.Label{}) {
				l.seen[loadID{file: id.file, toolchain: l.defaultToolchain}] = struct{}{}
			}
		}
	}

	return nil
}

// loadBuildConfig loads the buildfile into the provided toolchain settings object.
func (l *Loader) loadFile(file fs.SourceFile, settings *Settings) ([]graph.Item, error) {
	fmt.Printf("DEBUG: Loading file: %s in toolchain %s\n", file.Filename(), settings.toolchainLabel.UserVisibleString(false))
	root, err := l.inputFileManager.LoadFile(syntax.LocationRange{}, l.buildSettings, file)
	if err != nil {
		return nil, err
	}

	collector := &ItemCollector{}
	scope := settings.NewScope()
	ctx := scope.ExecContext().(*scopeContext)
	ctx.sourceDir = file.Dir()
	ctx.itemCollector = collector

	_, err = resolve.ExecuteNode(root, scope)
	if err != nil {
		return nil, err
	}

	return collector.Items, nil
}
