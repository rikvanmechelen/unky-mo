# The GitHub workflow's runner (.github/workflows/test.yml, ubuntu-latest = 26.04), for `make ci`:
# Go (the latest 1.25, as setup-go picks), tmux, git and node; a UTF-8
# locale (tmux turns \x1f, our field separator, into "_" without one) and
# a non-root user, like the runner.
FROM ubuntu:26.04
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl git tmux make nodejs rsync gcc libc6-dev \
    && rm -rf /var/lib/apt/lists/*
ARG GO_VERSION=1.25.14
RUN arch=$(dpkg --print-architecture) \
    && curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz" | tar -C /usr/local -xz
ENV LANG=C.UTF-8 SHELL=/bin/bash
ENV PATH=/usr/local/go/bin:/home/runner/go/bin:$PATH
RUN useradd -m runner
USER runner
RUN mkdir -p /home/runner/.cache /home/runner/go /home/runner/work
WORKDIR /home/runner/work
