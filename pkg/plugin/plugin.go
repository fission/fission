// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package plugins provides support for creating extensible CLIs
package plugin

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	cmdTimeout      = 5 * time.Second
	cmdMetadataArgs = "--plugin"
)

var (
	ErrPluginNotFound = errors.New("plugin not found")
	ErrPluginInvalid  = errors.New("invalid plugin")

	Prefix = "fission-"
)

// metadataDecodeOpts keeps v1's full decode leniency for plugin metadata.
// Third-party plugin binaries are external producers we don't control: allow
// duplicate JSON member names and invalid UTF-8 rather than newly rejecting
// output v1 accepted, and keep case-insensitive field matching — a plugin
// emitting {"Name": ...} populated Metadata.Name under v1 and must not
// silently stop doing so.
var metadataDecodeOpts = json.JoinOptions(
	jsontext.AllowDuplicateNames(true),
	jsontext.AllowInvalidUTF8(true),
	json.MatchCaseInsensitiveNames(true),
)

// ObjectMeta contains the metadata of a plugin.
// The only metadata that is guaranteed to be non-empty is the path and Name. All other fields are considered optional.
type Metadata struct {
	Name    string   `json:"name,omitempty"`
	Version string   `json:"version,omitempty"`
	Aliases []string `json:"aliases,omitempty"`
	Usage   string   `json:"usage,omitempty"`
	Path    string   `json:"path,omitempty"`
}

func (md *Metadata) AddAlias(alias string) {
	if alias != md.Name && !md.HasAlias(alias) {
		md.Aliases = append(md.Aliases, alias)
	}
}

func (md *Metadata) HasAlias(needle string) bool {
	return slices.Contains(md.Aliases, needle)
}

// Find searches the machine for the given plugin, returning the metadata of the plugin.
// The only metadata that is guaranteed to be non-empty is the path and Name. All other fields are considered optional.
// If found it returns the plugin, otherwise it returns ErrPluginNotFound if the plugin was not found.
func Find(ctx context.Context, pluginName string) (*Metadata, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// An executable with the requested name takes precedence over metadata.
	pluginPath, err := findPluginOnPath(pluginName)
	if err != nil {
		// A binary can declare a different name or additional aliases.
		names, candidates := discover(ctx)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if md := names[pluginName]; md != nil {
			return md, nil
		}
		// Resolve aliases after selecting the winner for every name.
		for _, md := range candidates {
			if names[md.Name] == md && md.HasAlias(pluginName) {
				return md, nil
			}
		}
		return nil, ErrPluginNotFound
	}

	return fetchPluginMetadata(ctx, pluginPath)
}

// Exec executes the plugin using the provided args.
// All input and output is redirected to stdin, stdout, and stderr.
func Exec(md *Metadata, args []string) error {
	cmd := exec.Command(md.Path, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// FindAll searches the machine for all plugins currently present.
func FindAll(ctx context.Context) map[string]*Metadata {
	plugins, _ := discover(ctx)
	return plugins
}

// Resolve each executable exactly as Find does. For metadata collisions,
// PATH order wins, with the filename order from ReadDir breaking ties.
func discover(ctx context.Context) (map[string]*Metadata, []*Metadata) {
	names := make(map[string]*Metadata)
	var candidates []*Metadata
	seen := make(map[string]bool)
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if ctx.Err() != nil {
			break
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, f := range files {
			if ctx.Err() != nil {
				return names, candidates
			}
			if !strings.HasPrefix(f.Name(), Prefix) {
				continue
			}
			candidate := filepath.Join(dir, f.Name())
			name := pluginFilename(candidate)
			if seen[name] {
				continue
			}
			selected, err := findPluginOnPath(name)
			if err != nil || !samePluginPath(selected, candidate) {
				continue
			}
			seen[name] = true
			md, err := fetchPluginMetadata(ctx, selected)
			if err != nil {
				continue
			}
			// A matching executable name takes precedence over a renamed copy.
			if names[md.Name] == nil || name == md.Name {
				names[md.Name] = md
				candidates = append(candidates, md)
			}
		}
	}
	return names, candidates
}

func samePluginPath(selected, candidate string) bool {
	if runtime.GOOS == "windows" {
		// LookPath can return a PATHEXT suffix with different casing.
		return strings.EqualFold(selected, candidate)
	}
	return selected == candidate
}

func pluginFilename(filename string) string {
	base := filepath.Base(filename)
	if runtime.GOOS == "windows" {
		base = strings.TrimSuffix(base, filepath.Ext(base))
	}
	return strings.TrimPrefix(base, Prefix)
}

func findPluginOnPath(pluginName string) (path string, err error) {
	binaryName := Prefix + pluginName
	path, err = exec.LookPath(binaryName)

	if err != nil || len(path) == 0 {
		return "", ErrPluginNotFound
	}
	return path, nil
}

// fetchPluginMetadata attempts to fetch the plugin metadata given the plugin path.
func fetchPluginMetadata(ctx context.Context, pluginPath string) (*Metadata, error) {
	d, err := os.Stat(pluginPath)
	if err != nil {
		return nil, ErrPluginNotFound
	}
	if m := d.Mode(); !m.IsRegular() || (runtime.GOOS != "windows" && m&0111 == 0) {
		return nil, ErrPluginInvalid
	}

	// Fetch the metadata from the plugin itself.
	buf := bytes.NewBuffer(nil)
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, pluginPath, cmdMetadataArgs)
	// A descendant may hold stdout open after the plugin exits or is
	// killed. Bound the wait for the pipe in either case.
	cmd.WaitDelay = time.Second
	cmd.Stdout = buf
	err = cmd.Run()
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.Join(ctx.Err(), err)
		}
		return nil, err
	}

	// Parse metadata if possible
	pluginName := pluginFilename(pluginPath)
	md := &Metadata{}
	err = json.Unmarshal(buf.Bytes(), md, metadataDecodeOpts)

	// If metadata could not be retrieved, or if no name was provided, use the filename of the binary
	if err != nil || len(md.Name) == 0 {
		md.Name = pluginName
	}
	md.Path = pluginPath
	md.AddAlias(pluginName)
	return md, nil
}
