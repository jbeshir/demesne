# Every download is pinned by version and SHA-256 through an ARG, so a bump
# changes the embedded-Dockerfile content hash and forces a rebuild.
ARG DEBIAN_TAG=trixie-slim

# The general image: build Windows programs with MinGW and run them, or any
# other Windows program, under Wine. It comes before the VC9 stages so that
# builders which run every stage up to the target don't download those.
FROM debian:${DEBIAN_TAG} AS wine

RUN dpkg --add-architecture i386 \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates \
        cmake \
        g++ \
        g++-mingw-w64-i686-posix \
        g++-mingw-w64-x86-64-posix \
        git \
        make \
        ninja-build \
        python3 \
        wine \
        wine32:i386 \
        wine64 \
    && rm -rf /var/lib/apt/lists/*

# The empty mscoree/mshtml overrides stop Wine offering to download Mono and
# Gecko, which would hang a sandbox with no egress.
ENV WINEPREFIX=/opt/wine \
    WINEDEBUG=-all \
    WINEDLLOVERRIDES="mscoree=;mshtml="

# Repositories are mounted with another owner, which git otherwise refuses.
# Environment config reaches both the Linux and the Windows git.
ENV GIT_CONFIG_COUNT=1 \
    GIT_CONFIG_KEY_0=safe.directory \
    GIT_CONFIG_VALUE_0=*

RUN wineboot --init && wineserver --wait

# Compile and run a program for each architecture, so a broken toolchain fails
# the image build rather than the first sandbox that uses it.
RUN set -eux; \
    cd /tmp; \
    printf '#include <windows.h>\n#include <cstdio>\n#include <vector>\nint main() { std::vector<int> v(3, 14); printf("%%d %%d\\n", v[0] * (int)v.size(), (int)sizeof(void*)); return GetTickCount() == 0; }\n' > smoke.cpp; \
    x86_64-w64-mingw32-g++ -static smoke.cpp -o smoke64.exe; \
    i686-w64-mingw32-g++ -static smoke.cpp -o smoke32.exe; \
    wine smoke64.exe | tr -d '\r' | grep -Fx '42 8'; \
    wine smoke32.exe | tr -d '\r' | grep -Fx '42 4'; \
    wineserver --wait; \
    rm -f smoke*

# The fetch stage keeps the 1.5 GB SDK ISO and the archives out of the final
# image.
FROM debian:${DEBIAN_TAG} AS fetch
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        7zip \
        aria2 \
        ca-certificates \
        curl \
        git \
        msitools \
        unzip \
        zstd \
    && rm -rf /var/lib/apt/lists/*

# Microsoft no longer hosts the Windows SDK 7.0 ISO, so it comes from two
# archived copies. The archive limits each connection's speed, hence the split
# download. It has its own layer so a later failure doesn't repeat it.
ARG SDK70_SHA256=65739fb0874cc17ea6962d8ce7915364c7161fa106ed1bf1c917924c18ac63ca
RUN set -eux; \
    path=http://download.microsoft.com/download/2/E/9/2E911956-F90F-4BFB-8231-E292A7B6F287/GRMSDK_EN_DVD.iso; \
    aria2c --quiet --split=8 --max-connection-per-server=4 --min-split-size=16M \
        --max-tries=10 --retry-wait=10 --checksum="sha-256=${SDK70_SHA256}" \
        --dir=/tmp/iso --out=GRMSDK_EN_DVD.iso \
        "https://web.archive.org/web/20161230154527id_/${path}" \
        "https://web.archive.org/web/20130601064541id_/${path}"

# Visual C++ 2008 SP1 (VC9) and Windows SDK 7.0 headers and libs, unpacked
# from that ISO. The script checks its size and SHA-256 again before use.
ARG VC9_TOOLSET_COMMIT=e9cd61bb47caeef77c56feb3f04b6979b1811160
RUN set -eux; \
    git init -q /tmp/vc9-toolset; \
    cd /tmp/vc9-toolset; \
    git fetch -q --depth 1 https://github.com/JohnsterID/vc9-toolset.git "${VC9_TOOLSET_COMMIT}"; \
    git checkout -q FETCH_HEAD; \
    VC9_ISO_DIR=/tmp/iso bash extract-vc9.sh /opt/vc9; \
    test -f /opt/vc9/VC/lib/msvcrt.lib; \
    test -f /opt/vc9/WinSDK/Include/Windows.h; \
    rm -rf /tmp/vc9-toolset

# Only the compiler, the linker, the object inspector and clang's own headers
# are kept from the LLVM archive, which is compressed with a 1 GB window that
# zstd only accepts when asked.
ARG LLVM_VERSION=23.1.7
ARG LLVM_SHA256=525654af41500b4ead89a02f1657d23fc1351ffb3950a936155fd19bf77c5322
RUN set -eux; \
    name="clang+llvm-${LLVM_VERSION}-x86_64-pc-windows-msvc"; \
    curl -fsSL -o /tmp/llvm.tar.zst \
        "https://github.com/llvm/llvm-project/releases/download/llvmorg-${LLVM_VERSION}/${name}.tar.zst"; \
    echo "${LLVM_SHA256}  /tmp/llvm.tar.zst" | sha256sum -c -; \
    mkdir -p /opt/llvm; \
    tar --use-compress-program='zstd -d --long=30' -xf /tmp/llvm.tar.zst -C /opt/llvm --strip-components=1 --wildcards \
        '*/bin/clang.exe' '*/bin/clang-cl.exe' \
        '*/bin/lld.exe' '*/bin/lld-link.exe' \
        '*/bin/llvm-readobj.exe' '*/lib/clang/*'; \
    rm /tmp/llvm.tar.zst

ARG PYTHON_VERSION=3.11.9
ARG PYTHON_SHA256=009d6bf7e3b2ddca3d784fa09f90fe54336d5b60f0e0f305c37f400bf83cfd3b
RUN set -eux; \
    curl -fsSL -o /tmp/python.zip \
        "https://www.python.org/ftp/python/${PYTHON_VERSION}/python-${PYTHON_VERSION}-embed-amd64.zip"; \
    echo "${PYTHON_SHA256}  /tmp/python.zip" | sha256sum -c -; \
    unzip -q /tmp/python.zip -d /opt/python; \
    rm /tmp/python.zip

ARG MINGIT_TAG=v2.56.1.windows.2
ARG MINGIT_VERSION=2.56.1.2
ARG MINGIT_SHA256=e9a9cad9be796c049d2bf709aadb728d85615011675b8e0c67548bda66f30d28
RUN set -eux; \
    curl -fsSL -o /tmp/mingit.zip \
        "https://github.com/git-for-windows/git/releases/download/${MINGIT_TAG}/MinGit-${MINGIT_VERSION}-64-bit.zip"; \
    echo "${MINGIT_SHA256}  /tmp/mingit.zip" | sha256sum -c -; \
    unzip -q /tmp/mingit.zip -d /opt/git; \
    rm /tmp/mingit.zip

# The general image plus Visual C++ 2008 (VC9), for programs that must link
# against its runtime.
FROM wine AS wine-vc9

ENV WINEPATH="C:\\tools\\llvm\\bin;C:\\Program Files\\Python311;C:\\Git\\cmd"

COPY --from=fetch /opt/llvm /opt/wine/drive_c/tools/llvm
COPY --from=fetch ["/opt/python/", "/opt/wine/drive_c/Program Files/Python311/"]
COPY --from=fetch /opt/git /opt/wine/drive_c/Git
COPY --from=fetch ["/opt/vc9/VC/", "/opt/wine/drive_c/Program Files (x86)/Microsoft Visual Studio 9.0/VC/"]
COPY --from=fetch ["/opt/vc9/WinSDK/", "/opt/wine/drive_c/Program Files/Microsoft SDKs/Windows/v7.0/"]

# Build scripts written for SDK 7.1 find the 7.0 headers and libs here.
RUN ln -s v7.0 "/opt/wine/drive_c/Program Files/Microsoft SDKs/Windows/v7.1"

# The compatibility flags stop clang emitting calls the VC9 runtime lacks.
RUN set -eux; \
    cd /tmp; \
    printf '#include <windows.h>\n#include <vector>\n#include <cstdio>\nint main() { std::vector<int> v(3, 14); printf("%%d %%d\\n", v[0] * (int)v.size(), (int)sizeof(void*)); return GetTickCount() == 0; }\n' > smoke.cpp; \
    vc='C:\Program Files (x86)\Microsoft Visual Studio 9.0\VC'; \
    sdk='C:\Program Files\Microsoft SDKs\Windows\v7.0'; \
    wine clang-cl.exe -m32 -fms-compatibility-version=15 /Zc:sizedDealloc- /nologo /EHsc /MT /imsvc"${sdk}\\Include" /imsvc"${vc}\\include" smoke.cpp /Fesmoke.exe \
        -fuse-ld=lld /link /LIBPATH:"${sdk}\\Lib" /LIBPATH:"${vc}\\lib"; \
    wine smoke.exe | tr -d '\r' | grep -Fx '42 4'; \
    wine python.exe --version; \
    wine git.exe --version; \
    wineserver --wait; \
    rm -f smoke.*
