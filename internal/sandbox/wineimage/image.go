// Package wineimage builds the demesne-owned `wine` sandbox image: Debian
// with 64- and 32-bit Wine and a Windows C++ toolchain in the Wine prefix
// (clang-cl + lld-link, Visual C++ 2008 SP1 and Windows SDK 7.0 headers and
// libs, Python, Git), so 32-bit Windows binaries that need the VC9 runtime
// can be built and run at egress=none. The Microsoft files are unpacked from
// Microsoft's SDK ISO on the host that builds the image; the image is not
// published. Rebuilds are content-hash keyed by the embedded Dockerfile via
// agentcommon.ImageBuilder, so any recipe change forces a fresh build.
package wineimage

import (
	"context"

	"github.com/jbeshir/demesne/internal/agents/agentcommon"
)

var imageBuilder = &agentcommon.ImageBuilder{
	Repo:       "demesne-wine",
	TmpPrefix:  "demesne-wine-build-*",
	Dockerfile: dockerfileBytes,
}

// Ensure builds the wine image if it isn't already present in the local
// Docker daemon and returns its fully-qualified ref. Safe for concurrent
// first-callers.
//
// The build always runs on the host docker daemon, so `image=wine` works for
// both host and nested callers. The first use pays the build, which downloads
// about 2 GB; every later use hits the cache.
func Ensure(ctx context.Context) (string, error) { return imageBuilder.Ensure(ctx) }
