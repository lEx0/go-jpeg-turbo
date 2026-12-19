.PHONY: test test-purego race vet vet-ports cover bench bench-compare fuzz levels rosetta gates

GO ?= go

# Extra flags for go test in the test, test-purego, race, levels and rosetta
# targets (rosetta adds them to its -short), e.g. make levels
# TESTFLAGS=-short.
TESTFLAGS ?=

# The exhaustive kernel tests make the packages slower than go test's
# default 10m timeout allows on a loaded machine, and the race detector
# makes them several times slower still. Under it internal/ycc converts a
# sample of its exhaustive inputs, and the internal/jpeg tests run their
# -short input sweeps unless -short is given explicitly (about 4 minutes
# instead of 27 to 39 on a shared 32-thread EPYC; see
# internal/jpeg/race_short_test.go): make race TESTFLAGS=-short=false runs
# the internal/jpeg sweeps in full.
TIMEOUT ?= 30m
RACETIMEOUT ?= 120m

test:
	$(GO) test -timeout $(TIMEOUT) $(TESTFLAGS) ./...

# The portable Go kernels (no assembly) on every architecture.
test-purego:
	$(GO) test -tags purego -timeout $(TIMEOUT) $(TESTFLAGS) ./...

race:
	$(GO) test -race -timeout $(RACETIMEOUT) $(TESTFLAGS) ./...

# go vet (asmdecl included) of the default and purego builds, and of both
# the amd64 and the arm64 assembly whatever the host is. Also the example
# programs, _tools/gencorpus (which regenerates testdata/corpus),
# _tools/progoracle (testdata/jpegenc), _tools/gates (make gates) and
# _tools/genstrip (internal/jpeg/x_enc_strip_gen.go), which ./... skips
# because their directories start with "_"; the ignore-tagged
# internal/cpuinfo/levels.go, which make levels runs (a file, so in a go
# vet of its own); and the benchmarks module, which ./... does not reach
# either. The examples use the package's API; _tools/progoracle, the
# benchmarks and levels.go also reach into internal/, and
# _tools/gencorpus, _tools/gates and _tools/genstrip import no package of
# this module.
EXAMPLES ?= ./_examples/decode ./_examples/encode ./_examples/batch
TOOLS ?= ./_tools/gencorpus ./_tools/progoracle ./_tools/gates ./_tools/genstrip
vet:
	$(GO) vet ./... $(EXAMPLES) $(TOOLS)
	$(GO) vet internal/cpuinfo/levels.go
	$(GO) vet -tags purego ./...
	GOARCH=amd64 $(GO) vet ./...
	GOARCH=arm64 $(GO) vet ./...
	cd benchmarks && $(GO) vet ./... && $(GO) vet -tags purego ./...

# go vet of other targets: the portable code (no assembly) on 32-bit,
# big-endian (s390x), other 64-bit and wasm targets, and the amd64
# assembly on an OS without the guard-page tests (freebsd). CI runs it on
# Linux; of these targets it tests only linux/386 (GOARCH=386 on amd64).
PORTS ?= linux/386 linux/arm linux/riscv64 linux/ppc64le linux/s390x linux/loong64 js/wasm wasip1/wasm freebsd/amd64
vet-ports:
	@set -e; for t in $(PORTS); do \
		echo "== go vet $$t"; \
		CGO_ENABLED=0 GOOS=$${t%/*} GOARCH=$${t#*/} $(GO) vet ./...; \
	done

# Coverage of the whole module: code that any package's tests run counts.
# CI measures it the same way for the README's badge, but with -short
# (see the coverage job in .github/workflows/ci.yml). Browse it with
# go tool cover -html=coverage.txt.
cover:
	$(GO) test -timeout $(TIMEOUT) -coverpkg=./... -coverprofile=coverage.txt ./...
	$(GO) tool cover -func=coverage.txt | tail -1

# This package against image/jpeg (impl=std|turbo, MB/s = megapixels/s);
# compare with benchstat -col /impl. JPEG_TURBO_LEVEL selects the kernels.
# The benchmarks are in internal/jpeg, with the code that package jpeg
# re-exports.
BENCH ?= Compat
bench:
	$(GO) test -run '^$$' -bench '$(BENCH)' -benchmem ./internal/jpeg

# This package against image/jpeg on the workloads of benchmarks/suite
# (decode, DecodeConfig, encode, 12 MP photos, saturation, peak memory),
# with the -tags purego build as a third column. Needs benchstat (go
# install golang.org/x/perf/cmd/benchstat@latest); about 20 minutes. The
# knobs are environment variables, e.g. make bench-compare ROUNDS=3 SAT=0,
# or PROG=1 for the progressive decodes too, which needs libjpeg-turbo's
# jpegtran and cjpeg; see the top of benchmarks/run.sh.
bench-compare:
	./benchmarks/run.sh

# Each fuzz target in FUZZ for FUZZTIME, e.g. make fuzz FUZZTIME=10m
# FUZZFLAGS=-parallel=8 or FUZZ=jpegdec:FuzzDecoder. A target is a fuzz
# function of internal/jpeg, or dir:Fuzz for one in another package
# directory. JPEG_TURBO_LEVEL selects the kernels. The fuzzer sees the
# coverage of Go code only, not of the assembly kernels: FuzzLevelKernels
# shapes its inputs to reach their paths (level_test.go). FuzzDecProgGen
# turns the fuzzer's bytes into a progressive stream (scan script, tables,
# entropy-coded data; decode_proggen_test.go), which gets further into the
# progressive decoder than mutations of a file do; FuzzXProgGen does the
# same for the serial kernel of the extended decoder. The other targets
# of the extended API: FuzzXBands (the final pass in bands against the
# core pass), FuzzEncoder (the extended encoder against jpeg.Encode and a
# reference encoder; then the coefficient store and the progressive
# encode of the same input, with a MaxMemory, against the sequential
# encode and both decoders), FuzzStoreReplay (the coefficient store of the
# progressive encoder against the sequential encode), FuzzHuffGen (the
# progressive encoder's Huffman table generator against internal/ljref's
# port of libjpeg-turbo's), FuzzProgScript (the progressive coders on
# filled and crafted stores with random scan scripts, against both
# decoders and internal/ljref), and the public API's, jpegdec:FuzzDecoder
# (against jpeg.Decode) and jpegenc:FuzzEncoder (against jpeg.Encode and
# the reference encoder, and with Progressive and MaxMemory against the
# same encode without them and both decoders).
FUZZ ?= FuzzCompatDecode FuzzDecCompatFast FuzzCompatEncode FuzzLevelKernels FuzzDecProgGen \
	FuzzXProgGen FuzzXBands FuzzEncoder FuzzStoreReplay FuzzHuffGen FuzzProgScript \
	jpegdec:FuzzDecoder jpegenc:FuzzEncoder
FUZZTIME ?= 60s
FUZZFLAGS ?=
fuzz:
	@set -e; for t in $(FUZZ); do \
		case $$t in \
		*:*) p=./$${t%%:*}; f=$${t#*:};; \
		*) p=./internal/jpeg; f=$$t;; \
		esac; \
		echo "== $$p $$f"; \
		$(GO) test -run '^$$' -fuzz "^$${f}\$$" -fuzztime $(FUZZTIME) $(FUZZFLAGS) $$p; \
	done

# go test ./internal/jpeg once per JPEG_TURBO_LEVEL this machine supports
# (go only on arm64; go, sse41, avx2, avx512 on an x86-64-v4 machine): the
# comparisons with image/jpeg through each level's kernels. The list is
# taken first and must not be empty: the shell ignores a failing command
# in a for loop's word list, so a levels.go that does not build would
# otherwise run no test and succeed.
levels:
	@set -e; lv=$$($(GO) run internal/cpuinfo/levels.go); [ -n "$$lv" ]; \
	for l in $$lv; do \
		echo "== JPEG_TURBO_LEVEL=$$l"; \
		JPEG_TURBO_LEVEL=$$l $(GO) test -timeout $(TIMEOUT) $(TESTFLAGS) ./internal/jpeg; \
	done

# The tests of internal/..., jpeg/..., jpegdec/... and jpegenc/... built
# for amd64 and run under Rosetta 2 on an Apple silicon Mac (G3,
# docs/extended-api.md §11), once per x86 level that Rosetta runs:
# JPEG_TURBO_LEVEL=go and sse41; avx2, which needs ROSETTA_ADVERTISE_AVX=1
# (without it Rosetta reports no AVX and the tests reject the level); and
# a GOAMD64=v3 build at the default level (avx2 there), whose binary
# starts only with that variable. AVX-512 and its extensions need a real
# machine (CI's levels job, when its runner has them). JPEG_TURBO_LEVEL
# selects the kernels of the tests of internal/jpeg (level_test.go) and,
# through internal/leveltest, of jpegdec and jpegenc; internal/dct and
# internal/ycc test every level the CPU reports in each leg, and the
# drop-in facade's tests (jpeg/) run at the default level. On an amd64
# machine the same commands run natively. -short by default (on an M5
# Pro, 48 to 53 s per leg for internal/jpeg and 12 to 16 s for jpegdec,
# 210 s for the four legs); TESTFLAGS adds to it, e.g.
# make rosetta TESTFLAGS=-short=false for the full sweeps (several times
# longer under the translation). -count=1 because the test cache does
# not know ROSETTA_ADVERTISE_AVX, which Rosetta reads, not the tests:
# without it, the avx2 leg would reuse the go leg's results of the
# packages that test every level the CPU reports (internal/dct,
# internal/ycc), which saw no AVX. Rosetta's timings say
# nothing about x86: this target is for correctness only.
ROSETTAFLAGS ?= -short
ROSETTAPKGS ?= ./internal/... ./jpeg/... ./jpegdec/... ./jpegenc/...
rosetta:
	@set -e; for v in "JPEG_TURBO_LEVEL=go" "JPEG_TURBO_LEVEL=sse41" \
		"JPEG_TURBO_LEVEL=avx2 ROSETTA_ADVERTISE_AVX=1" \
		"GOAMD64=v3 JPEG_TURBO_LEVEL= ROSETTA_ADVERTISE_AVX=1"; do \
		echo "== GOARCH=amd64 $$v"; \
		env GOARCH=amd64 $$v $(GO) test -count=1 -timeout $(TIMEOUT) $(ROSETTAFLAGS) $(TESTFLAGS) $(ROSETTAPKGS); \
	done

# The drop-in gates of docs/extended-api.md §11 (go run ./_tools/gates;
# its doc comment has the details): G1, the machine code and the -m=2
# decisions of the hot functions of the codec against GATESBASE, for
# arm64 and amd64 at GOAMD64=v1 and v3 (cross-compiled); G4, the size of
# the decoder; G5, no code of the extended API in a program that uses
# package jpeg alone (no symbol of the module that the same program
# built at GATESBASE lacks, but the allowed ones), and its size (built
# with -trimpath, without the padding of the segments to pages) against
# the same program built at GATESBASE; G6 and G7, their tests. GATESBASE is checked out with git
# worktree add under a temporary directory and removed afterwards. It is
# the last commit before phase 0 of the extended API until phase 0 is
# merged, and then its merge commit. GATESFLAGS passes flags and gate
# names, e.g. make gates GATESFLAGS='-keep -work /tmp/gates g1'. Not here:
# G2 (benchstat of the codec's benchmarks against the base, on a quiet
# machine) and G3 (the test targets above and make rosetta).
GATESBASE ?= 435f5e4
GATESFLAGS ?=
gates:
	$(GO) run ./_tools/gates -go $(GO) -base $(GATESBASE) $(GATESFLAGS)
