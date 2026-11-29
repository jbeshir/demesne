package codereview

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// reviewRoot writes files into a fresh review directory and opens it.
func reviewRoot(t *testing.T, files map[string]string) *os.Root {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		writeTestFile(t, filepath.Join(dir, name), data)
	}
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	return root
}

const testGoMod = `module example.com/app

go 1.22

require (
	github.com/BurntSushi/toml v1.6.0
	golang.org/x/mod v0.41.0
	example.com/forked v1.0.0
	example.com/local v0.0.0
)

replace example.com/forked => example.com/fork v1.2.0

replace example.com/local => ./third_party/local
`

func TestExternalSymbols_GoImportsMapToModuleCache(t *testing.T) {
	review := reviewRoot(t, map[string]string{
		testHeadGoMod: testGoMod,
		"head/cmd/app/main.go": `package main

import (
	"fmt"
	"example.com/app/internal/util"
	"github.com/BurntSushi/toml"
	"golang.org/x/mod/modfile"
	"example.com/forked/pkg"
	"example.com/local"
	"example.com/unrequired"
)
`,
		"gomodcache/github.com/!burnt!sushi/toml@v1.6.0/decode.go": "package toml\n",
	})

	got := externalSymbols(review, []string{"cmd/app/main.go", "README.md"})
	assert.Equal(t, []GoImport{
		{Import: "example.com/forked/pkg", Module: "example.com/fork", Version: testV120,
			SourceDir: "gomodcache/example.com/fork@v1.2.0"},
		{Import: "example.com/local", Module: "./third_party/local", SourceDir: "head/third_party/local"},
		{Import: "github.com/BurntSushi/toml", Module: "github.com/BurntSushi/toml", Version: "v1.6.0",
			SourceDir: "gomodcache/github.com/!burnt!sushi/toml@v1.6.0", Installed: true},
		{Import: "golang.org/x/mod/modfile", Module: "golang.org/x/mod", Version: "v0.41.0",
			SourceDir: "gomodcache/golang.org/x/mod@v0.41.0"},
	}, got.Go)
}

func TestExternalSymbols_GoNestedModuleAndDeletedFile(t *testing.T) {
	review := reviewRoot(t, map[string]string{
		testHeadGoMod:          "module example.com/root\n",
		"head/tools/go.mod":    "module example.com/tools\n\nrequire example.com/root v1.0.0\n",
		"head/tools/x/main.go": "package main\n\nimport \"example.com/root/lib\"\n",
	})

	got := externalSymbols(review, []string{"tools/x/main.go", "gone.go"})
	require.Len(t, got.Go, 1)
	assert.Equal(t, "example.com/root", got.Go[0].Module)
}

func TestExternalSymbols_TSSpecifiers(t *testing.T) {
	review := reviewRoot(t, map[string]string{
		"head/package.json": `{"dependencies": {"react": "^18.0.0", "@scope/ui": "1.0.0"},
			"devDependencies": {"vitest": "^1.0.0"}}`,
		"head/node_modules/react/package.json":  `{"name": "react", "version": "18.2.0"}`,
		"head/node_modules/lodash/package.json": `{"name": "lodash", "version": "4.17.21"}`,
		"head/src/app.tsx": `import React from 'react';
import { Button } from "@scope/ui/button";
import './styles.css';
import local from '../lib/local';
import fs from 'node:fs';
import path from 'path';
export { x } from "lodash/fp";
const later = await import('vitest');
const alias = require('@/components/x');
`,
	})

	got := externalSymbols(review, []string{"src/app.tsx"})
	assert.Equal(t, []NodePackage{
		{Package: "@scope/ui", SourceDir: "head/node_modules/@scope/ui"},
		{Package: testLodash, Version: testLodashVer, SourceDir: "head/node_modules/lodash", Installed: true},
		{Package: testReact, Version: testReact182, SourceDir: "head/node_modules/react", Installed: true},
		{Package: "vitest", SourceDir: "head/node_modules/vitest"},
	}, got.Node)
}

func TestExternalSymbols_ManifestChanges(t *testing.T) {
	review := reviewRoot(t, map[string]string{
		"base/go.mod":           "module m\n\nrequire (\n\ta.com/x v1.0.0\n\tb.com/y v1.0.0\n)\n",
		testHeadGoMod:           "module m\n\nrequire (\n\ta.com/x v1.1.0\n\tc.com/z v0.1.0 // indirect\n)\n",
		"base/package.json":     `{"dependencies": {"left-pad": "1.0.0"}}`,
		"head/web/package.json": `{"devDependencies": {"vite": "^5.0.0"}}`,
		"base/package-lock.json": `{"lockfileVersion": 3, "packages": {"": {"version": "1.0.0"}, ` +
			`"node_modules/react": {"version": "18.2.0"}, "node_modules/left-pad": {"version": "1.0.0"}}}`,
		"head/package-lock.json": `{"lockfileVersion": 3, "packages": {"": {"version": "1.0.1", ` +
			`"dependencies": {"react": "^18.0.0"}}, "node_modules/react": {"version": "18.3.1"}, ` +
			`"node_modules/left-pad": {"version": "1.0.0"}, "node_modules/scheduler": {"version": "0.23.2"}, ` +
			`"node_modules/react/node_modules/react": {"version": "17.0.0"}}}`,
	})

	got := externalSymbols(review, []string{goModName, packageJSON, "web/package.json", packageLock, "web/yarn.lock"})
	assert.Equal(t, []ManifestChange{
		{File: goModName, Name: "a.com/x", Before: testV100, After: "v1.1.0"},
		{File: goModName, Name: "b.com/y", Before: testV100},
		{File: goModName, Name: "c.com/z", After: testV010, Indirect: true},
		{File: "package.json", Name: "left-pad", Before: testNPM100},
		{File: "web/package.json", Name: "vite", After: "^5.0.0"},
		{File: packageLock, Name: testReact, Before: testReact182, After: "18.3.1"},
		{File: packageLock, Name: "react/node_modules/react", After: "17.0.0", Indirect: true},
		{File: packageLock, Name: "scheduler", After: "0.23.2", Indirect: true},
	}, got.ManifestChanges)
	assert.Equal(t, []string{packageLock, "web/yarn.lock"}, got.ChangedLockfiles)
}

func TestExternalSymbols_NothingExternal(t *testing.T) {
	got := externalSymbols(reviewRoot(t, map[string]string{"head/README.md": "hi"}), []string{"README.md"})
	assert.Equal(t, ExternalSymbols{
		Go: []GoImport{}, Node: []NodePackage{}, ManifestChanges: []ManifestChange{}, ChangedLockfiles: []string{},
	}, got)
}

func TestExternalSymbols_SymlinkOutsideReviewNotFollowed(t *testing.T) {
	review := reviewRoot(t, map[string]string{})
	outside := filepath.Join(t.TempDir(), "secret.go")
	writeTestFile(t, outside, "package x\n\nimport \"evil.com/x\"\n")
	require.NoError(t, review.MkdirAll("head", 0o750))
	require.NoError(t, review.Symlink(outside, "head/link.go"))

	assert.Empty(t, externalSymbols(review, []string{"link.go"}).Go)
}

func TestNewImports_HeadOnlyImportsOfChangedFiles(t *testing.T) {
	review := reviewRoot(t, map[string]string{
		testHeadGoMod: testGoMod,
		"head/a.go": "package app\n\nimport (\n\t\"github.com/BurntSushi/toml\"\n\t\"golang.org/x/mod/modfile\"\n" +
			"\t\"golang.org/x/mod/semver\"\n\t\"example.com/forked/pkg\"\n\t\"example.com/local\"\n)\n",
		"base/a.go":         "package app\n\nimport \"golang.org/x/mod/modfile\"\n",
		"base/gone.go":      "package app\n\nimport \"github.com/BurntSushi/toml\"\n",
		"head/package.json": `{"dependencies": {"react": "^18.0.0", "zod": "^3.0.0", "left-pad": "^1.0.0"}}`,
		"head/package-lock.json": `{"lockfileVersion": 3, "packages": {"": {}, ` +
			`"node_modules/zod": {"version": "3.22.4"}}}`,
		"head/web/app.ts": "import React from 'react';\nimport { z } from 'zod';\nimport pad from 'left-pad';\n",
		"base/web/app.ts": "import pad from 'left-pad';\n",
	})

	got := newImports(review, []string{"a.go", "gone.go", "web/app.ts"})

	assert.Equal(t, []importedDependency{
		{ecosystem: ecosystemGo, name: "example.com/fork", version: testV120, exact: true},
		{ecosystem: ecosystemGo, name: "golang.org/x/mod", version: "v0.41.0", exact: true},
		{ecosystem: ecosystemNPM, name: testReact, version: "^18.0.0"},
		{ecosystem: ecosystemNPM, name: testZod, version: "3.22.4", exact: true},
	}, got)
}
