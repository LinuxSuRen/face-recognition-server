#!/usr/bin/env bash
# Downloads the ONNX Runtime shared library expected by onnxruntime_go and
# links it into ./onnxruntime-lib so CGO builds need no system installation.
#
# Pin the exact version with ONNXRUNTIME_VERSION; archives whose checksum is
# not pinned below are accepted with a warning unless ONNXRUNTIME_SHA256 is
# provided. ONNXRUNTIME_ASSET overrides the release asset name for uncommon
# platforms.
set -euo pipefail

VERSION="${ONNXRUNTIME_VERSION:-1.31.0}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
THIRD_PARTY="$REPO_ROOT/third_party"
LINK="$REPO_ROOT/onnxruntime-lib"

case "$(uname -s)" in
    Linux) platform_os=linux ;;
    Darwin) platform_os=osx ;;
    *)
        echo "unsupported OS $(uname -s); install onnxruntime manually and set FACE_RECOGNITION_ORT_LIB" >&2
        exit 1
        ;;
esac
case "$(uname -m)" in
    x86_64 | amd64) platform_arch=x64 ;;
    arm64 | aarch64)
        if [ "$platform_os" = linux ]; then
            platform_arch=aarch64
        else
            platform_arch=arm64
        fi
        ;;
    *)
        echo "unsupported architecture $(uname -m); install onnxruntime manually and set FACE_RECOGNITION_ORT_LIB" >&2
        exit 1
        ;;
esac

asset="${ONNXRUNTIME_ASSET:-onnxruntime-${platform_os}-${platform_arch}-${VERSION}}"
target="$THIRD_PARTY/$asset"
case "$platform_os" in
    linux) lib_name=libonnxruntime.so ;;
    osx) lib_name=libonnxruntime.dylib ;;
esac
lib_path="$target/lib/$lib_name"

# checksums of the assets this project has verified end to end
declare -A pinned_sha256=(
    ["linux-x64"]="cc5c72baf5ae5c8238a6841f0897227be2d02826b9cf98eaf02fdefaeeb03a57"
    ["linux-aarch64"]="c5b8b3cca31f3d643a3b313b8f42e2d0f16a4fcefd02cda343d97bd5306afaab"
)
key="${platform_os}-${platform_arch}"
expected="${ONNXRUNTIME_SHA256:-${pinned_sha256[$key]:-}}"

if [ -f "$lib_path" ]; then
    echo "onnxruntime $asset already unpacked: $lib_path"
else
    mkdir -p "$THIRD_PARTY"
    archive="$THIRD_PARTY/$asset.tgz"
    url="https://github.com/microsoft/onnxruntime/releases/download/v${VERSION}/${asset}.tgz"
    echo "downloading $url"
    curl -fL --retry 4 --retry-delay 3 -C - -o "$archive" "$url"
    if [ -n "$expected" ]; then
        actual="$(sha256sum "$archive" | awk '{print $1}')"
        if [ "$actual" != "$expected" ]; then
            rm -f "$archive"
            echo "sha256 mismatch for $asset: got $actual, want $expected" >&2
            exit 1
        fi
    else
        echo "warning: no pinned sha256 for $key; computed $(sha256sum "$archive" | awk '{print $1}')" >&2
    fi
    tar -xzf "$archive" -C "$THIRD_PARTY"
    rm -f "$archive"
fi

if [ ! -f "$lib_path" ]; then
    echo "expected $lib_path after unpacking $asset" >&2
    exit 1
fi
ln -sfn "$target/lib" "$LINK"
echo "onnxruntime ready: $LINK/$lib_name (version $VERSION)"
echo "FACE_RECOGNITION_ORT_LIB is not required for local builds anymore"
