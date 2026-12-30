# The Mistral Vibe test image (Mistral Vibe epic, issue 511; CI reuses it):
# the official mistral-vibe release wheel, checksum verified, and the tools
# the harness drives it with. backsight itself is never baked in: run.sh
# mounts a development build read-only, so no rebuild per change.
FROM debian:trixie@sha256:9c6e381421d0f48d1b8133e573f33c185ee16cbf505eda9c4a8a4791b25ea8a6

RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl jq zstd sqlite3 procps git python3 python3-pip python3-venv \
 && rm -rf /var/lib/apt/lists/*

# The release wheel and its sha256, as PyPI lists the file's digest
# (https://pypi.org/pypi/mistral-vibe/<version>/json, the manylinux
# x86_64 wheel; Vibe needs Python >= 3.12, trixie's is 3.13). Its direct
# dependencies are exactly pinned by the wheel's own metadata; like the
# apt packages above, they resolve at build time.
ARG VIBE_VERSION=3.2.9
ARG VIBE_SHA256=6876c601f4f997c98c4b375f17f27a80d98724181251e1e17df1fe6a67d0268e
RUN set -eu; d=$(mktemp -d); \
    whl="mistral_vibe-${VIBE_VERSION}-cp312-abi3-manylinux_2_28_x86_64.whl"; \
    curl -fsSL -o "$d/$whl" "https://files.pythonhosted.org/packages/70/46/b1b18c3f4247fb9713a902a4ab73f5f8c6e59aaa01cba62b6749f4009dba/$whl"; \
    echo "${VIBE_SHA256}  $d/$whl" | sha256sum -c -; \
    python3 -m venv /opt/vibe; \
    /opt/vibe/bin/pip install --no-cache-dir "$d/$whl"; \
    ln -sf /opt/vibe/bin/vibe /usr/local/bin/vibe; \
    rm -rf "$d"; \
    vibe --version

# A plain user: Vibe and backsight never run as root in the tests. run.sh
# runs the container as the caller's uid (its files in the output folder
# stay the caller's), so the home is open to any uid.
RUN useradd -m -u 1000 -s /bin/bash tester && chmod 0777 /home/tester
USER tester
WORKDIR /home/tester
