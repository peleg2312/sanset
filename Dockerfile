# One static binary (UI embedded), nothing else. Build it first with `make build`.
# BASE can point at a base image in the internal registry; scratch needs none.
# There are no system CA roots in this image: set ca_file per source.
ARG BASE=scratch
FROM ${BASE}
COPY bin/sanset /sanset
USER 65532:65532
ENTRYPOINT ["/sanset"]
