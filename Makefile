.PHONY: test
DIST=dist
BINDIR=.

BASENAME=freecad-librarian
PROGRAM=$(BINDIR)/$(BASENAME)
LAST_RELEASE=

REPO=$(shell go list | head -n 1)
IMAGE=$(BASENAME)
VERSION ?= $(shell ./utils/version.sh)
DOCKER=podman
PACKAGE=$(DIST)/$(basename $(notdir $(PROGRAM)))-$(shell go env GOOS)-$(shell go env GOARCH).zip


.PHONY: $(PROGRAM)

all: $(PROGRAM)

compile: $(PROGRAM)

$(PROGRAM): $(BINDIR)
	mkdir -p $(dir $@)
	CGO_ENABLED=0 go build -trimpath -ldflags="-X '$(REPO)/program.Version=${VERSION}'" -o $(PROGRAM)

package: $(PACKAGE)

$(PACKAGE): $(PROGRAM)

# These next 2 recipes know how to make .zip and .tar files, which are used implicitly in making the package
%.zip:
	mkdir $(dir $@)
	zip -j $@ $?

%.tar.gz %.tgz:
	mkdir $(dir $@)
	tar -czf $@ -C $(dir $<) $(notdir $<)



install:
	go install -ldflags="-X '$(REPO)/program.Version=${VERSION}'"


.PHONY: image test-image
image:
	$(DOCKER) build --build-arg VERSION=$(VERSION) -t $(IMAGE) .

test-image: image
	./deploy/test_image.sh $(IMAGE)

# FreeCAD, for deploy/freecad-convert@.service
CONVERTER_IMAGE=freecad-librarian-converter

.PHONY: image-converter lock-converter test-converter
image-converter:
	podman build -t $(CONVERTER_IMAGE) converter

lock-converter:
	./converter/lock.sh > converter/lock.txt.tmp
	mv -f converter/lock.txt.tmp converter/lock.txt

test-converter: image-converter
	./converter/test_converter.sh

test:
	go test -v ./...

# The page in a real browser. internal/web/static/page.spec.js says what PLAYWRIGHT is.
.PHONY: test-page
test-page: $(PROGRAM)
	@test -n "$(PLAYWRIGHT)" || { echo "Set PLAYWRIGHT: see internal/web/static/page.spec.js"; exit 1; }
	PLAYWRIGHT="$(abspath $(PLAYWRIGHT))" SERVER="$(abspath $(PROGRAM))" node --test internal/web/static/page.spec.js

vet:
	go vet ./...

changelog: CHANGELOG.md
CHANGELOG.md: .chglog/config.yml
	git chglog $(LAST_RELEASE) >$@

.chglog/config.yml: go.mod
	sed -i.bak -e "s|repository_url:.*|repository_url: https://$(REPO)|" $@

HOOKS=$(shell git rev-parse --git-path hooks)
ifeq ($(wildcard $(HOOKS)/pre-push),)
$(warning Nothing keeps private information out of a push from this clone: run "make hooks". See README.md.)
endif

hooks: .git/hooks/pre-commit $(HOOKS)/pre-push

# Refuses a push that would publish private information: see utils/check-private.sh.
$(HOOKS)/pre-push: utils/check-private.sh
	printf '#!/bin/sh\nexec "$$(git rev-parse --show-toplevel)/utils/check-private.sh" --hook "$$@"\n' > $@
	chmod +x $@

.git/hooks/pre-commit: .pre-commit-config.yaml
	pre-commit install
	pre-commit install --hook-type commit-msg


info::
	@echo BASENAME=$(BASENAME)
	@echo PROGRAM=$(PROGRAM)
	@echo IMAGE=$(IMAGE)


update-repo:
	./utils/update-repo.sh $(NEWREPO)

tools:
	go install honnef.co/go/tools/cmd/staticcheck@latest
	go install github.com/go-critic/go-critic/cmd/gocritic@latest
	go install github.com/securego/gosec/v2/cmd/gosec@latest
