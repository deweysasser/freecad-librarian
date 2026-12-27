# The server. The converter has an image of its own, in converter/. "make image" builds this one, and
# deploy/test_image.sh checks that it runs as docs/deploying.md says.
FROM docker.io/library/golang:1.27.0@sha256:4013ae0f9e7994f8535c58c811f8f863fbed38b72e0d51e6592156f758d66146 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=development
RUN CGO_ENABLED=0 go build -trimpath -o /freecad-librarian \
    -ldflags="-s -w -X 'github.com/deweysasser/freecad-librarian/program.Version=$VERSION'"

FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /freecad-librarian /freecad-librarian
# It listens on all of the container's own addresses: which of the host's lead there is for "podman run" to say.
# TMPDIR is where SQLite puts what does not fit in memory, as nothing else can be written to.
ENV FCL_LISTEN=0.0.0.0:8080 FCL_DATA=/data FCL_LIBRARY=/library TMPDIR=/data \
    FCL_CONVERTER=/run/freecad-convert/convert.sock
# Any other user will do too. It must be able to write to /data, and to /library for uploads.
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/freecad-librarian"]
CMD ["serve"]
