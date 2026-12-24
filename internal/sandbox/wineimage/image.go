// Package wineimage builds the demesne-owned Wine sandbox images from one
// Dockerfile:
//
//   - `wine`: Debian with 64- and 32-bit Wine, the MinGW-w64 and native C++
//     compilers, CMake, Ninja and Make, for building Windows programs and
//     running them at egress=none.
//   - `wine-vc9`: the same plus clang-cl, lld-link, the Visual C++ 2008 SP1
//     and Windows SDK 7.0 headers and libs, and Windows Python and Git, for
//     32-bit programs that need the VC9 runtime. The Microsoft files are
//     unpacked from Microsoft's SDK ISO on the host that builds the image;
//     the image is not published.
//
// Rebuilds are content-hash keyed by the embedded Dockerfile via
// agentcommon.ImageBuilder, so any recipe change forces a fresh build.
package wineimage

import (
	"context"

	"github.com/jbeshir/demesne/internal/agents/agentcommon"
)

var wineBuilder = &agentcommon.ImageBuilder{
	Repo:       "demesne-wine",
	TmpPrefix:  "demesne-wine-build-*",
	Dockerfile: dockerfileBytes,
	Target:     "wine",
}

var vc9Builder = &agentcommon.ImageBuilder{
	Repo:       "demesne-wine-vc9",
	TmpPrefix:  "demesne-wine-vc9-build-*",
	Dockerfile: dockerfileBytes,
	Target:     "wine-vc9",
}

// Ensure builds the wine image if it isn't already present in the local
// Docker daemon and returns its fully-qualified ref. Safe for concurrent
// first-callers.
//
// The build always runs on the host docker daemon, so `image=wine` works for
// both host and nested callers. The first use pays the build; every later use
// hits the cache.
func Ensure(ctx context.Context) (string, error) { return wineBuilder.Ensure(ctx) }

// EnsureVC9 is Ensure for the wine-vc9 image. Its first build also downloads
// about 2 GB.
func EnsureVC9(ctx context.Context) (string, error) { return vc9Builder.Ensure(ctx) }
