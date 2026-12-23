FROM python:3.11-slim

# Minimal read-only log analysis toolkit. Intentionally omits curl/wget/ssh.
RUN apt-get update && apt-get install -y --no-install-recommends \
      ripgrep jq gawk coreutils gzip bzip2 xz-utils \
    && rm -rf /var/lib/apt/lists/*

USER 65534:65534
WORKDIR /workspace
CMD ["sleep", "infinity"]
