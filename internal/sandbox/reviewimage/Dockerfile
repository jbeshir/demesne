# The review image is the agent's own image (its CLI and wrapper runtime)
# plus git, to diff and archive the repository under review, and the Go
# toolchain, to resolve module dependencies so stages can read their source.
# GOTOOLCHAIN=auto fetches a newer toolchain through the module proxy when a
# go.mod demands one; -modcacherw keeps the module cache removable.
ARG AGENT_IMAGE
FROM golang:1 AS go

FROM ${AGENT_IMAGE}
COPY --from=go /usr/local/go /usr/local/go
RUN apt-get update \
    && apt-get install -y --no-install-recommends git \
    && rm -rf /var/lib/apt/lists/*
ENV PATH=/usr/local/go/bin:$PATH GOTOOLCHAIN=auto GOFLAGS=-modcacherw
