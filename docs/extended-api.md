# Extended API v2: `jpegdec`, `jpegenc`, progressive encoding, faster progressive decoding

Spec v2 (2026-12-16). It replaces spec v1 (Nov 2026, line numbers at 8ebae17) and covers the request "Extended API + progressive jpeg encoder/decoder" under the rule of 2026-12-10: progressive decoding gets faster only through the extended API, and `jpeg/` keeps its output and its speed. It builds on the correctness-first proposal of the 2026-12-16 design round, with the review's grafts and corrections. Line numbers refer to `jpeg/*.go` at **01774b0** (main 435f5e4 plus spec v1); after phase 0 the same code is in `internal/jpeg/`. **MEAS** means measured on the M5 Pro (arm64, go1.27.1, bench lock held), with its source; **EST** means estimated and not measured. The research prototypes behind the MEAS figures are scratch copies, not in the tree (Sources, end).

## 0. What changed since v1, and why

| v1 | v2 | Why |
|---|---|---|
| §1 non-goals: "progressive encode", "entropy-parallel progressive decoding (eobRun and tables span scans)" | Both removed. New, narrower non-goal: parallel decoding *inside* one progressive scan without RST markers | User request. Since the CVE-2026-142766 port, eobRun and the bit reader reset at every scan (scan.go:200-205), and Huffman tables can be snapshotted per SOS. A jpegtran port was byte-identical in 207/207 runs, so progressive encoding has a byte oracle (§7.2) |
| §3.1 `Limits.MaxScans` | Dropped | The core rejects scan 101 with `UnsupportedError("too many scans")` (`maxScans`, reader.go:50-54; check scan.go:66-69). MaxScans ≥ 100 is dead, and checked before `processSOS` it would turn that error into a `*LimitError` |
| §4.6 MaxMemory at H3, before `processSOS` | At H4, inside the first `makeImg` (scan.go:188-190), after the SOS header and coefBits checks (:145-180) | jpeg.Decode reports a `FormatError` for a bad first SOS header before it allocates |
| H3 runs limits | H3 is only the header stop for `GetFeatures` (before `processSOS`, reader.go:666-670) | `configOnly` cannot be reused: it returns at the SOF when JFIF is present (reader.go:651-653), and APP14 and DRI may follow the SOF |
| §3.1 `NewDecoderBytes(...) *Decoder // aliases data` | Returns an error, never writes data; go-webp's overlap rule for Into destinations; package `DecodeIntoContext`, `DecodeIntoNativeContext` | `NewDecoderBytes`, the overlap rule and `DecodeIntoContext` (package function and method) for parity with go-webp v2.1.0 (d5ea480; `NewDecoderBytes` 1d17555, `spare()` decoder/into.go, webp/decode.go:54, decoder/context.go:48); `DecodeIntoNativeContext` by analogy (go-webp has no IntoNative) |
| §3.2 | `Progressive`, `MaxMemory`, `ErrMemoryLimit`, `ErrOptions`, package `EncodeContext`; a progressive encode issues one Write, after the whole file is built | User request; go-webp v2.1.0 `EncodeContext` |
| §4.3 "progressive scans stay serial … at most about 1.1x" | Forked serial kernels (MEAS −10.0% geomean) in jpegdec; scan pipeline with UseThreads (MEAS prototype 2.25–2.78x, planning 1.8–2.3x) | §8. The final pass is 10–16% of decode time on default-script files (25–29% spectral-only), not 8% |
| §5.2 H1 `ext *extState`, hooks as direct method calls | H1 `ext xHooks`, an interface assigned only by `NewXDecoder` | The linker keeps every method a reachable function calls directly, even through an always-nil pointer: MEAS (linktest, go1.27.1, arm64 and amd64) a drop-in-only binary kept `(*extState).scanConcrete` and its callee; with an interface field neither was linked |
| §4.6 "nil ctx means Background" | ctx must be non-nil | Standard library convention (staticcheck SA1012) |
| §5.1 error variables, mandatory | Own commit, but raised as a user decision (Q3) | It lowers `jpeg`'s allocation counts (444q92 200 → 9), visible against the 2026-12-10 rule |
| §5.1 "compat and fuzz tests stay in `jpeg/`" | All 27 white-box test files move to `internal/jpeg` | The go1.27.6 tolerance is white-box (`sfTolerated` scanfix_test.go:310, which wraps `sfViolation` :134, `decodeOldEOBRun` :244 and `sfExactPath` :253): compat_test.go:237 and concurrent_test.go:73 call `sfTolerated`, decode_reads_test.go:209 calls `sfExactPath` |
| §5.3 "an AC size above 10 (possible at q=100) falls back to the standard tables" | Unreachable; a defensive error and a test | \|AC\| ≤ 1020 for 8-bit samples, DC in [−1024, 1016] (§2), MEAS with the repo's FDCT |
| §5.4 G2 on EPYC; LLC gate | G2 on M5 only; G1 cross-compiled for amd64; Rosetta correctness (`make rosetta`); new G6 fork sentinel and G7 fast-path counters; LLC gate deferred | The EPYC (151.115.91.60) and the Windows boxes are gone |
| §6 every kernel has an AVX-512 version | New AVX-512 variants wait for hardware that can run them (Q7) | Rosetta stops at AVX2; CI's levels job reaches AVX-512 only by chance of runner CPU |
| §7 oracle "DeepEqual to `jpeg.Decode` and `image/jpeg.Decode`"; 1120-file corpus | jpegdec strict against `jpeg.Decode`; image/jpeg comparisons stay in the moved, tolerant compat tests; 1196 files | CI's Go versions (`["1.27","stable"]`, ci.yml:97) predate the go1.27.6 fix |
| §8 "IntoNative progressive −15..−25% (29% madvise)"; "final pass is 8%" | −1..−5.5% warm (MEAS, P5); final pass 10–16% on default-script files (MEAS, §8.1) | sample(1) puts madvise at 0.1%; the pprof figure was an artefact |
| §9 phase 0 3–4 days; tracks 0A–3D | 4–6 days; new tracks 0D, PD1, PD2, PE1, PE2, PE3; 0C mostly done | 27 test files and the tolerance move; `benchmarks/` exists since 2026-11-23 |
| Line numbers at 8ebae17; `Sizeof(decoder{})` 14 936 B | 01774b0; 15 208 B with the `ext` interface field (15 192 B today) | 83 commits of drift, mostly the CVE port (reader.go +19, scan.go +30..35) |

Spec v1's answers stand: names `jpegdec`/`jpegenc`, the `PkgPath` change of the error types is accepted, no budget knob, Fancy upsampling in phase 2. v1's Q4 (which phase follows phase 1) is replaced by Q1.

## 1. Goals and non-goals

**Goals.**
1. Opt-in `jpegdec` and `jpegenc`, shaped like go-webp v2.1.0 (NewDecoder/Options/DecodeInto/…Context, NewEncoder/Encode/EncodeContext/Release, UseThreads, one process-wide helper budget). Importing them changes nothing in `jpeg`; neither registers with `image`.
2. Zero options reproduce the drop-in: `Decode` is DeepEqual to `jpeg.Decode` (errors too), `jpegenc.Encode` writes `jpeg.Encode(w, m, nil)`'s bytes.
3. Phase 1 as in v1: UseThreads and DecodeInto with reusable buffers, Reset, GetFeatures, Limits, context.
4. **Progressive encoding** (`jpegenc.Options.Progressive`): quantized coefficients equal those of the sequential encode with the same options, so every pixel inside the bounds decodes identically; from the SOF2 marker to EOI the bytes equal libjpeg-turbo 3.2.0 `jpegtran -copy none -progressive` of that sequential encode.
5. **Faster progressive decoding, in jpegdec only**: forked serial kernels always, a scan pipeline with UseThreads; every result DeepEqual to `jpeg.Decode`, every error equal.
6. No speedup merges without an oracle that is not the new code, a kill criterion, and a test that proves its fast path ran (G7).
7. `jpeg/` keeps its output and its speed (§11). Merge bar: M5 numbers, amd64 correctness under Rosetta, amd64 machine-code identity (G1); amd64 timings when hardware exists (Q7).

**Non-goals, kept from v1.** Behaviour changes, pools or helpers in `jpeg/`; speculative or self-synchronising Huffman; int16 rings in the sequential pipeline; serial coefficient batching (decode_bench_test.go:36-48); restart markers added by UseThreads; default limits; lenient modes; arithmetic, 12-bit, lossless, hierarchical; djpeg-identical output.

**New non-goals.**
- Any progressive speedup inside `jpeg/` (2026-12-10).
- Parallel decoding inside one progressive scan without RST: EOB runs and the bit position chain from block to block.
- Interleaving scans row by row on one thread: MEAS 0.97–1.00x (decresearch pipe3).
- Block smoothing, partial or preview output on truncated input (`jpeg.Decode` returns nil and an error), libjpeg's error behaviour (warnings for bad progression, `JERR_BAD_DCT_COEF` on DC overflow, zeros for missing data).
- libjpeg-style restart counting in non-interleaved scans (we keep std's count, decode_scan.go:388-389).
- Trellis quantisation, mozjpeg or jpegli tables, adaptive quantisation, scan search: they change or search coefficients, so there is no oracle.
- Byte identity with cjpeg: our FDCT (internal/dct/dct.go), Cb constants (internal/ycc/ycc_go.go:52) and (sum+2)>>2 downsampling differ from libjpeg's.
- In v2: public custom scan scripts (Q4), Progressive with RestartInterval (Q5), int16 coefficient storage in jpegdec, new AVX-512 code (Q7), the LLC gate.

## 2. Facts this design relies on (01774b0)

- **Scan rules.** Ah, Al ≤ 13 and Ah = Al+1 (scan.go:151-154). Per-coefficient Annex G tracking `coefBits` (scan.go:157-180) runs before `makeImg` (:188-190) and the coefficient `make` (:191-198). AC scans have one component (:148-150). A sequential component scanned twice is rejected.
- **Scan locality.** `d.bits` and `eobRun` reset at every scan (scan.go:200-205; `decKeepEOBRun`, reader.go:185-192, is test-only); dispatch at :206-209. A progressive scan therefore depends only on its start offset, the Huffman tables at its SOS, `d.ri`, the frame, and the coefficients and masks of the blocks it visits.
- **Disjoint writes.** DC scans touch only `b[0]` (`decBlockDCFirst` decode_progressive.go:52, `decBlockDCRefine` :92, exact paths `decBlockExact` scan.go:241 with zigEnd=0 and `refine` :307). AC scans touch `b[1..63]` and the nz mask; `decNonZero` (decode_progressive.go:206-213) reads zig 1..63 only.
- **Reconstruction** runs once at EOI (reader.go:695-699) with the `decQuant` current then, skips never-scanned components (scan.go:415-418, whose planes stay 0), and writes only blocks with `by·v < height`, `bx·h < width` (:422-424, :438-440). Blocks outside a component's ⌈Xi/8⌉×⌈Yi/8⌉ grid are never visible in progressive output.
- **Restart counting.** Non-interleaved progressive scans count MCU-loop iterations, i.e. groups of hi·vi blocks (decode_scan.go:388-389; go1.27.1 `image/jpeg/scan.go:318`). Scans of components with hi·vi > 1 (luma in 4:2:0, 4:2:2, 4:4:0) lose sync with per-block intervals and fail with "missing 0xff00 sequence"; 1x1 chroma, gray and 4:4:4 scans decode. MEAS (2026-12-16): `jpegtran -progressive -restart 1` and `-restart 4B` of 4:2:0 files fail in both image/jpeg go1.27.1 and `jpeg.Decode`, djpeg decodes them; the gray and 4:4:4 variants decode (README:434-439).
- **Fast-path state.** `fast` is cleared statically for an undefined table or fewer than `decMinFastBlocks` (decode_scan.go:36) blocks (:250-275), and when `br.load` fails at scan start (:288; it cannot after the reset). A cleared `fast` invalidates the component's mask for later scans (:300-302), as does a failed reload after the exact path (:371-377). LUTs are pointers (`decLUT`, huffman.go:44) built lazily by `decBuildLUT` (decode_huffman.go:208, which calls `decFillLUT` at :213; defined :236).
- **Huffman tables.** A DHT with zero codes is rejected (huffman.go:146-147). The K.3 AC tables (writer.go:96-152) have no EOBn symbols for n ≥ 1.
- **Coefficient bound.** For 8-bit samples |F(u,v)| ≤ (32·127 + 32·128)/8 = 1020, reached at (4,4), (4,0), (0,4); DC ∈ [−1024, 1016]. MEAS (encmap) with the repo's FDCT and a unit quantizer: exactly these extremes. So a quantized AC value has magnitude category ≤ 10 and a DC difference ≤ 11 at any quality and Al.
- **Encoder.** `jpeg.Encode` (writer.go:384-455) always writes 4:2:0 for colour (`writeSOF0`, :307 hard-codes `"\x22\x11\x11"`), one DQT segment (:279-286), the K.3 tables (:315-333). An empty image (MEAS: RGBA 0×5, Gray 7×0) decodes with a nil error in image/jpeg and `jpeg.Decode`.
- **Sizes and allocations.** `unsafe.Sizeof(decoder{})` = 15 192 B (MEAS, `go vet` constant assertion, arm64 and amd64); 15 208 B with H1's 16-byte interface field. Allocations per decode (MEAS, `testing.AllocsPerRun`): 444q92 200 (image/jpeg 196), 420q75 11 (7), progressive q85 21 (14), 422q92rst 49 (45); with `error`-typed error variables 9, 9, 15, 9.
- **Test assets.** Corpus 1196 files (testdata/corpus, including 143 `progrst`, 64 `*_scansN`, 12 `*_seqscansN`, odd sizes 1x1…257x131); progressive generator `pgRandomJPEG` (decode_proggen_test.go:581), `TestDecProgGen` :958, `pgCompareCoeffs` :1017, `FuzzDecProgGen` :1125; `TestDecBlockProgVsExact` (decode_huffman_test.go:481); `TestDecReadTraces` (decode_reads_test.go:275); `TestEncAllocs` (encode_test.go:838).

## 3. Package layout

```
jpeg/              facade: error aliases, Options, Reader, DefaultQuality, Decode/DecodeConfig/Encode wrappers, RegisterFormat;
                   example_test.go (package jpeg_test), internal/registertest, black-box facade tests
internal/jpeg/     package jpeg: today's codec (git mv), all white-box tests (incl. scanfix tolerance), hooks, x_*.go
  decoder   x_decoder.go x_output.go x_padding.go                     (1A)
            x_rst.go (1B)  x_pipe.go (1C)  x_bands.go (1D)
            x_prog_kern.go  x_prog_fork_test.go (G6)                   (PD1)
            x_prog_record.go  x_prog_pipe.go                           (PD2)
  encoder   x_enc.go x_enc_strip.go x_enc_strip_gen.go x_enc_append.go (3A)
            x_enc_raw.go x_enc_bands.go                                (3B)
            x_enc_store.go x_enc_std.go x_enc_huffgen.go x_enc_prog.go x_enc_markers.go  (PE1)
            x_enc_prog_mt.go (PE2)   x_enc_opt.go x_enc_meta.go x_enc_rst.go (3D)
internal/workers/ internal/bufpool/    go-webp v2.1.0 ports
internal/ctxio/                        go-webp v2.1.0 port: reads the input under a context
internal/encref/                       reference encoder of the subsamplings (C-E0), for tests (3A)
internal/leveltest/                    JPEG_TURBO_LEVEL for the tests of jpegdec and jpegenc
internal/ycc/ internal/dct/            + phase 2/3 kernels, optional progressive prepare kernels (PE3)
jpegdec/ jpegenc/                      opt-in API
benchmarks/        separate module (exists); add jpegdec/jpegenc codecs and progressive inputs
_tools/gates/      G1 (arm64, amd64 v1, amd64 v3), G4, G5, G6, G7 checks
_tools/genstrip/   generates x_enc_strip_gen.go from encode_strip.go
_tools/progoracle/ regenerates the jpegtran golden manifest (needs libjpeg-turbo 3.2.x; never in CI)
_tools/gencorpus/  exists (regenerates all of testdata/corpus, os.RemoveAll first, main.go:38-40);
                   1B adds RST and progressive inputs additively (new output subdirectory or -only flag)
testdata/jpegenc/  golden.txt (SHA-256 of jpegtran tails) and a few small golden files
```

`internal/jpeg` keeps the package name `jpeg`; `jpeg.FormatError = core.FormatError` and `UnsupportedError` are aliases, so `%T`, messages and `errors.As` are unchanged and only `PkgPath` changes. go doc shows an alias without its methods, so their doc comments spell out `Error() string`. `Options` and `Reader` are not aliases (changed in phase 0 review): the facade declares them as image/jpeg does, so that go doc shows `Options.Quality` and Reader's methods and `Options` keeps the facade's `PkgPath`; `Encode` passes `(*core.Options)(o)`, a conversion between identical underlying types that costs nothing. Opt-in code lives in `x_*.go` with `x`/`X`/`ext`-prefixed identifiers (G5 greps them, and compares the module's symbols with the base's). Core code reaches it only through dynamic dispatch on `d.ext`, an interface (`xHooks`) whose only assignment, `&extState{…}`, is in `core.NewXDecoder` (called only by jpegdec). Go's linker keeps the methods of a type only if a reachable function calls them directly or converts the type to an interface; with no reachable conversion, drop-in binaries link no `x_` code. A nil-guarded direct call through `*extState` would not do: MEAS (linktest, go1.27.1, arm64 and amd64) such a binary kept the hook method and its callee although the pointer was never set. Why the move happens in phase 0 rather than with an `init` bridge in `jpeg/`: MEAS, a decode+encode program is 2 485 266 B (arm64) and 2 654 160 B (amd64) with the drop-in against 2 307 954 / 2 375 376 B with image/jpeg; the opt-in code is EST 100–200 KB, so any path that makes it reachable from `jpeg` (init bridge, exported entry point) costs every drop-in user EST 4–8% binary size against G5's 0.5%; `go:linkname` is unchecked, and a generated mirror would create a second `FormatError` type.

## 4. Public API

### 4.1 jpegdec

```go
// Package jpegdec decodes JPEG images as jpeg.Decode does, with opt-in helper
// goroutines and reusable memory. Every image and error it returns is what
// jpeg.Decode returns for the same bytes (reflect.DeepEqual); options change
// only how it gets there. Progressive images take a faster path with the same
// results. Importing jpegdec changes nothing in package jpeg and registers no
// format with package image.
package jpegdec

type Options struct {
	// UseThreads lets a decode borrow idle helpers from a process-wide budget
	// (GOMAXPROCS-1, shared with jpegenc, separate from go-webp's). It never
	// waits for a helper. Images and errors are those of the serial decode for
	// any budget, GOMAXPROCS and schedule; only a cancelled ctx can end a call
	// differently (see DecodeContext).
	UseThreads bool
	// Upsampling applies to DecodeInto and DecodeIntoRGBA only (Fancy: phase 2).
	Upsampling Upsampling
	// Limits bound what one decode allocates; zero fields mean no limit.
	Limits Limits
}

type Upsampling uint8

const (
	Nearest Upsampling = iota // == draw.Draw(dst, b, Decode's image, b.Min, draw.Src)
	Fancy                     // libjpeg-turbo triangle filter (4:2:2, 4:2:0, 4:4:0)
)

// Limits for untrusted input. There is no scan limit: every decode rejects a
// 101st scan with jpeg.Decode's UnsupportedError("too many scans"), and Ah/Al
// <= 13 bounds the refinements per coefficient.
// Recommended for untrusted input: {MaxPixels: 1 << 28, MaxMemory: 2 << 30}.
type Limits struct {
	// MaxPixels is compared with width*height right after a valid SOF.
	MaxPixels int64
	// MaxMemory is compared at the first SOS, after its header is validated
	// and before any plane or coefficient memory is allocated, with the padded
	// planes, plus 264 bytes per block of every component of a progressive
	// frame (an upper bound: only scanned components are allocated), plus
	// DecodeInto's output. A value equal to the limit passes.
	MaxMemory int64
}

var ErrLimit = errors.New("jpegdec: limit exceeded") // errors.Is matches every *LimitError

type LimitError struct {
	Limit      string // "MaxPixels" or "MaxMemory"
	Value, Max int64
}

func (e *LimitError) Error() string
func (e *LimitError) Is(target error) bool

type (
	FormatError      = core.FormatError // the types jpeg.Decode returns
	UnsupportedError = core.UnsupportedError
)

type ColorSpace uint8

const (ColorGray ColorSpace = iota + 1; ColorYCbCr; ColorRGB; ColorCMYK; ColorYCCK)

// Features is the frame as known at the first SOS marker; a later APP0/APP14
// can change ColorSpace and Decode's type, as with jpeg.DecodeConfig.
type Features struct {
	Width, Height, Components int
	Factors                   [4][2]uint8 // declared H, V per component
	Flex                      bool        // non-standard sampling: Decode returns 4:4:4
	ColorSpace                ColorSpace
	Progressive               bool
	RestartInterval           int // DRI in force at the first SOS; 0 if none
}

// Ratio is Decode's YCbCr ratio; ok only for ColorYCbCr without Flex.
func (f Features) Ratio() (r image.YCbCrSubsampleRatio, ok bool)

// Decoder keeps its memory between calls: once warm, Reset followed by a
// DecodeInto* or DecodeIntoNative call without UseThreads allocates nothing
// for an input of the same layout (size, colour space, sampling, baseline or
// progressive) as an earlier one (Decode returns a new image; UseThreads adds
// a few allocations per helper).
// Not safe for concurrent use.
type Decoder struct{ /* unexported */ }

// NewDecoder reads r to EOF (jpeg.Decode stops at most 4 KB past EOI), so it
// consumes trailing bytes and fails if r does. It returns read errors and
// option errors (a negative limit) only; headers are parsed lazily.
func NewDecoder(r io.Reader, options *Options) (*Decoder, error)
// NewDecoderBytes decodes data in place. data is never written and may be
// shared by several Decoders; it must not change while the Decoder uses it.
// A destination plane that overlaps data is reused only up to where data
// begins (go-webp v2.1.0's rule). It returns option errors only.
func NewDecoderBytes(data []byte, options *Options) (*Decoder, error)
func (d *Decoder) Reset(r io.Reader) error // keeps options and memory
func (d *Decoder) ResetBytes(data []byte)
// GetFeatures parses the headers up to the first SOS marker. It fails exactly
// when jpeg.Decode fails before that marker, or at it for want of a SOF
// ("missing SOF marker"), or, with no SOS, with Decode's error; the error is
// Decode's. Errors in the first SOS header itself are left to Decode.
func (d *Decoder) GetFeatures() (Features, error)

// Decode returns what jpeg.Decode(bytes.NewReader(input)) returns.
func (d *Decoder) Decode() (image.Image, error)
// DecodeContext returns ctx.Err() unwrapped if it observes cancellation (all
// helpers have exited by then); otherwise Decode's result. ctx must be non-nil.
func (d *Decoder) DecodeContext(ctx context.Context) (image.Image, error)
// DecodeIntoNative is Decode reusing dst's memory (§5.1).
func (d *Decoder) DecodeIntoNative(dst image.Image) (image.Image, error)
func (d *Decoder) DecodeIntoNativeContext(ctx context.Context, dst image.Image) (image.Image, error)
// DecodeInto writes packed NRGBA (A = 255) under go-webp's contract (§5.1).
func (d *Decoder) DecodeInto(dst *image.NRGBA) (*image.NRGBA, error)
func (d *Decoder) DecodeIntoContext(ctx context.Context, dst *image.NRGBA) (*image.NRGBA, error)
// DecodeIntoRGBA writes DecodeInto's bytes.
func (d *Decoder) DecodeIntoRGBA(dst *image.RGBA) (*image.RGBA, error)
func (d *Decoder) DecodeIntoRGBAContext(ctx context.Context, dst *image.RGBA) (*image.RGBA, error)
// Phase 2: the Y plane when Decode returns Gray or YCbCr (chroma entropy-decoded,
// not reconstructed); otherwise draw.Draw's bytes into *image.Gray.
func (d *Decoder) DecodeIntoGray(dst *image.Gray) (*image.Gray, error)
func (d *Decoder) DecodeIntoGrayContext(ctx context.Context, dst *image.Gray) (*image.Gray, error)

// Package functions read r to EOF (checking ctx before every Read) and borrow
// a pooled Decoder; safe for concurrent use.
func Decode(r io.Reader, options *Options) (image.Image, error)
func DecodeContext(ctx context.Context, r io.Reader, options *Options) (image.Image, error)
func DecodeInto(r io.Reader, dst *image.NRGBA, options *Options) (*image.NRGBA, error)
func DecodeIntoContext(ctx context.Context, r io.Reader, dst *image.NRGBA, options *Options) (*image.NRGBA, error)
func DecodeIntoNative(r io.Reader, dst image.Image, options *Options) (image.Image, error)
func DecodeIntoNativeContext(ctx context.Context, r io.Reader, dst image.Image, options *Options) (image.Image, error)
```

Progressive decoding has no option: jpegdec always uses the forked serial kernels (§8.3); UseThreads adds the parallel final pass and the scan pipeline. A test-only `xKnobs` disables each stage.

### 4.2 jpegenc

```go
// Package jpegenc encodes like jpeg.Encode; nil or zero Options write
// jpeg.Encode(w, m, nil)'s bytes. Progressive and optimized coding change how
// the same quantized coefficients are coded, never the coefficients.
package jpegenc

// Subsampling is its own type: image.YCbCrSubsampleRatio's zero value is 4:4:4.
type Subsampling uint8

const (
	SubsamplingAuto   Subsampling = iota // jpeg.Encode's choice: gray for *image.Gray, else 4:2:0
	Subsampling444
	Subsampling422
	Subsampling420                       // 3 components even for *image.Gray
	Subsampling440
	SubsamplingGray                      // 1 component from any source
	SubsamplingSource                    // keep a *image.YCbCr's 444/422/420/440 planes; else Auto
)

type Options struct {
	Quality     int  // 0 = jpeg.DefaultQuality; 1..100; anything else fails NewEncoder
	Subsampling Subsampling
	// UseThreads borrows helpers from the budget shared with jpegdec; the bytes
	// are those of the serial encode. At-read images convert serially.
	UseThreads bool

	// Progressive writes a progressive JPEG (SOF2) with libjpeg's default scan
	// script (jpeg_simple_progression: 10 scans for three components, 6 for
	// one) and a Huffman table optimised for every scan; OptimizeHuffman is
	// implied, because the standard tables cannot code progressive EOB runs.
	// The quantized coefficients are those of the encode without Progressive,
	// so a decoder gives the same samples everywhere inside the bounds (MCU
	// padding outside them may differ). From the SOF2 marker to EOI the bytes
	// equal what libjpeg-turbo 3.2.0's `jpegtran -copy none -progressive`
	// writes for that encode. The whole image's coefficients are held while
	// encoding (about 2.1 bytes per pixel for gray, 3.2 for 4:2:0, 4.3 for
	// 4:2:2 and 4:4:0, 6.4 for 4:4:4; pooled), and the file is written with
	// one Write once complete. An empty image is written as without
	// Progressive (a progressive stream would need empty Huffman tables, which
	// decoders reject). Progressive files are larger than optimised sequential
	// ones at very low quality and for very small images.
	Progressive bool

	// MaxMemory bounds the coefficient store of a progressive encode (and of
	// OptimizeHuffman); 0 means no limit. Exceeding it returns ErrMemoryLimit
	// before anything is allocated or written. Other encodes keep O(width)
	// memory and ignore it.
	MaxMemory int64

	// Phase 3b, added with the features:
	// RestartInterval is MCUs per restart interval of a sequential encode; 0 is
	// none. NewEncoder rejects it with Progressive: image/jpeg and jpeg.Decode
	// cannot decode restart intervals in non-interleaved scans of components
	// sampled above 1x1, i.e. luma in 4:2:0, 4:2:2 and 4:4:0 (they count
	// groups of h·v blocks, not blocks).
	RestartInterval int
	// OptimizeHuffman writes optimal tables (Annex K.2) for a sequential
	// encode; the image decodes DeepEqual to the encode without it.
	OptimizeHuffman bool
	ICC, EXIF, XMP  []byte // APP2 (chunked), APP1, APP1
	Comment         string
}

var (
	ErrOptions     = errors.New("jpegenc: invalid options") // wrapped; the message names the field
	ErrReleased    = errors.New("jpegenc: Encode called after Release")
	ErrMemoryLimit = errors.New("jpegenc: coefficient store exceeds MaxMemory")
)

// Encoder reads src in place when it encodes (unlike go-webp, which snapshots
// src): src must not change while a call runs, and changing it between calls
// changes the output. Safe for concurrent use; scratch is per call and pooled.
type Encoder struct{ /* unexported */ }

func NewEncoder(src image.Image, options *Options) (*Encoder, error) // validates options, bounds
// Encode: without Progressive or OptimizeHuffman the number and sizes of
// Writes are unspecified and on error w may hold a prefix; with either, the
// file is built in memory and w receives exactly one Write, issued only after
// the whole file is built, so an error or cancellation before that point
// writes nothing (that Write may itself fail after a partial write).
func (e *Encoder) Encode(w io.Writer) error
// EncodeContext returns ctx.Err() unwrapped once it observes cancellation.
// ctx must be non-nil.
func (e *Encoder) EncodeContext(ctx context.Context, w io.Writer) error
// Append allocates only if cap(dst) is short; on error it returns dst.
func (e *Encoder) Append(dst []byte) ([]byte, error)
func (e *Encoder) AppendContext(ctx context.Context, dst []byte) ([]byte, error)
// Release waits for running calls and drops src; later calls return
// ErrReleased. Idempotent, nil-safe, optional.
func (e *Encoder) Release()
func Encode(w io.Writer, src image.Image, options *Options) error
func EncodeContext(ctx context.Context, w io.Writer, src image.Image, options *Options) error
```

### 4.3 API decisions

- **Optimisation is forced with Progressive.** libjpeg does the same (jcmaster.c:771-774 in 3.2.0; `jpegtran -progressive` equals `-progressive -optimize` on 13/13 images, MEAS encresearch), the K.3 tables have no EOBn symbols, and fixed progressive tables would have no oracle. `Progressive` without `OptimizeHuffman` is accepted and documented as implied rather than rejected, so callers need not set both.
- **Only libjpeg's default script in v2** (Q4): it is the script decoders are tuned for and the only one with an external byte oracle today. A later `Scans []Scan` field with `DefaultScans(n)` ("nil means the default") can coexist (phase 4, §15).
- **Header style stays `jpeg.Encode`'s** (SOI, no JFIF APP0, one DQT segment); the coding from the SOF on is libjpeg's. The SOF payload already equals jpegtran's (MEAS, segment dump of p960 q75).
- **go-webp divergences, documented** (Q8): the Decoder is stateful with Reset (go-webp's is immutable) because reuse is the phase 1 win; `GetFeatures` is lazy and returns an error because a JPEG header parse can fail with Decode's errors; jpegdec has `Limits` (go-webp has an internal allocation cap); the encoder reads src in place; `UseThreads` names the encoder's thread option too (go-webp's encoder uses `ThreadLevel`); `readAll` is go-webp's without its `GetFeaturesPrefix` early stop (a JPEG prefix rarely proves invalidity before SOS; phase 4).

## 5. Decoder semantics

### 5.1 Input, reuse and the DecodeInto contracts

**Input and reset.** The core reads through `xSliceReader` behind `fill()` (reader.go:197-218): one 4 KB memcpy per refill, about 1% (EST, v1). `readAll` is go-webp v2.1.0's (decoder/decoder.go:182: size hint from `Len`/`Stat`, 64 KiB first read, ×4 growth; ctx checked before every Read through an `internal/ctxio`-style reader). Each call runs `x.d = decoder{}` (15 208 B with H1, under 1 µs), zeroing all state the drop-in assumes zero: nComp, maxH/V, quant, eobRun, `nScans` (reader.go:156), `coefBits` (:160), bits, bytes, huff.nCodes, flex, `progCoeffs`, `decNZ`, `decNZValid`, and `decKeepEOBRun`/`decKeptEOBRun` false. It then reattaches only the retained 4 KB decLUTs (`decLUTValid=false`) and scratch. Coefficient and mask buffers stay in `extState` and reach the decoder only through H5 at their component's first SOS: reattaching them at reset would be wrong, because a non-nil `progCoeffs[ci]` skips the allocation (scan.go:194), `reconstructProgressiveImage` reconstructs every non-nil component (scan.go:415-418) where Decode leaves never-scanned planes at zero, and a non-nil `decNZ[ci]` skips `decNZValid[ci]=true` (decode_scan.go:296-299). Nothing else carries across calls. Holding the core by value saves Decode's 16 KB allocation. Results do not depend on read chunking (`TestDecReadTraces`, decode_reads_test.go:275). A read error other than `io.EOF` is returned even where `jpeg.Decode` would have finished before reaching it (documented).

**Lazy buffers (H5).** `progCoeffs[ci]` is handed out cleared where Decode allocates it (scan.go:195), with a cleared `decNZ[ci]` and `decNZValid[ci]=true`. That matches decode_scan.go:296-299: nothing reads the mask before the component's first AC scan.

**DecodeIntoNative(dst).** The output type is predicted at the first SOS: Gray (1 component), YCbCr (3, not `isRGB()` reader.go:786), RGBA (3, `isRGB()`), CMYK (4). If dst has that type, each plane whose capacity reaches Decode's MCU-padded length is resliced to it; only short planes are replaced. Lengths: Y 8·maxH·mxx × 8·maxV·myy, chroma CStride × padded rows, Gray 8mxx × 8myy; RGBA/CMYK have a 4wh Pix and scratch planes. On success dst gets Decode's Rect, strides, ratio and slices and is returned, DeepEqual to Decode apart from capacity (zero-size frames keep nil planes). nil or another type gets new memory. A late APP0/APP14 that changes the type returns a new image after using dst's bytes as scratch. On error fields are unchanged; bytes within capacity may be overwritten. No SubImages, no concurrent use. With `NewDecoderBytes`, a plane overlapping the input is used only up to the input's start (go-webp `spare()`).

**Padding.** Interleaved sequential scans write every padded block. Decode leaves zero in blocks that non-interleaved sequential scans skip (decode_scan.go:116-126), progressive blocks beyond `by*v<height`, `bx*h<width` (scan.go:422-424, :438-440), and whole never-scanned planes (:415-418). Phase 1 clears reused planes at the first SOS unless the scan is sequential with every component, or the image is gray (reader.go:409 forces h=v=1): baseline pays nothing, progressive EST about 2%. Phase 2 (2D) clears only the L-shaped complement of each component's written rectangle.

**DecodeInto, DecodeIntoRGBA** (go-webp's contract). dst is raw memory; Rect and Stride are ignored. If `cap(Pix) ≥ 4wh` (after the overlap rule), `Pix[:4wh]` is written in place without clearing, otherwise allocated. On success Pix (capacity kept), Stride = 4w and Rect = (0,0)-(w,h) are set and dst is returned; nil allocates. On error fields are unchanged. Phase 1 converts from scratch planes at EOI; phase 2 converts per MCU row for a single interleaved baseline scan and re-decodes in plane mode on a second SOS or a late colour change.

### 5.2 Formats and oracles

| Output | Definition | Oracle |
|---|---|---|
| Decode, IntoNative | `jpeg.Decode` | DeepEqual to `jpeg.Decode`, equal error (strict, every mode and thread setting). image/jpeg is compared by the moved compat tests, with the go1.27.6 tolerance (`sfStdFixed`, scanfix_test.go:113) |
| Into*, Nearest | 444/422/420/440 and flex: `imageutil.DrawYCbCr`; 411/410: scalar `color.YCbCrToRGB` via `COffset`; Gray: Y,Y,Y,255; RGB: copy; CMYK/YCCK: `color.CMYKToRGB` | `draw.Draw(dst, b, m, b.Min, draw.Src)` into `*image.RGBA` and `*image.NRGBA` (same bytes: opaque) |
| Fancy | `ycc.Fancy*Ref` (§12), then `color.YCbCrToRGB` | the Refs composed; PSNR against djpeg as a sanity check only |
| IntoGray | §4.1 | Decode's Y rows, or `draw.Draw` |

### 5.3 UseThreads: sequential decode (v1, re-referenced)

**Guarantee.** For any input, budget, GOMAXPROCS and thresholds: a DeepEqual image, an equal error and the same buffer use as serial. Every block runs the same kernel with the same table at the same offset; helpers never decide errors. Per sequential scan (H6): RST groups if usable, else the pipeline from `xPipeMinBlocks`, else the unchanged loop. At EOI, packed conversion runs in bands of at least 64 rows.

**RST groups.** After the SOS header, find FF D0–D7 a word at a time (as decode_huffman.go:441; entropy 0xFF is always stuffed). Usable: exactly ceil(nMCU/ri)−1 markers before any other marker, cyclic, no FF fill (non-FF garbage is fine; serial `findRST`, scan.go:520-553, skips it). Groups of at least 4 intervals and 250 µs run on helpers, each on a private core copy (own bits, bytes, eobRun, DC, decUndo; shared huff with prebuilt LUTs, decQuant and planes, block-disjoint), over `data[start:end]` with end including the closing FF Dn, so exact-path reads and errors are serial's (EOF would turn `errMissingFF00` into `errShortHuffmanData`). `readByteStuffedByte` (reader.go:254-291) never consumes FF Dn. `xScanSeqRange` copies `decScanSeq`'s loop (decode_scan.go:52-179) over an MCU range, keeping the restart-count quirk and skips. The caller decodes the last group from just after the preceding RST. Any helper error: join, restore scan-start state, rerun serially. Equivalent because serial resets bits, DC and eobRun at each RST (`decProcessRST`, scan.go:216-236) and reads the same bytes.

**Pipeline.** `xScanSeqPipe` is `decScanSeq` with the store replaced by `slot.pos[k] = ci<<30 | by<<15 | bx`; the helper runs `DequantIDCTStore` (`reconstructBlock` for flex) per entry. int32 coefficients, 3 slots of about 100 µs (at most 512 KB), batches ramping 1, 2, 4 MCU rows, go-webp `handOff` (internal/vp8/threads.go:174-179). RST, the exact fallback and errors stay on the caller, which joins at scan end. Ceiling 1/(entropy share): 1.47x at 4:2:0, 1.26x gray (v1 EST). Dropped if it gains under 10% on M5 (and on amd64 once a box exists).

Progressive frames: §8.

### 5.4 Errors

`FormatError`/`UnsupportedError` as `jpeg.Decode` on the same bytes; read errors verbatim; `*LimitError`; `ctx.Err()`.

## 6. Encoder semantics

### 6.1 Paths

| Options | Path | Output |
|---|---|---|
| zero, or Quality only | core `Encode` (writer.go:384) with the quality mapped | `jpeg.Encode`'s bytes |
| Subsampling, UseThreads (sequential) | `x_enc_strip*.go` + unchanged `encCode`, or 3B bands | v1: bytes equal serial; subsampling equals a test-only reference encoder |
| Progressive (± OptimizeHuffman) | store, then progressive coder (§6.3) | jpegtran 3.2.0 `-progressive` tail of the sequential encode |
| OptimizeHuffman (3D) | store, then sequential coder with optimal tables, **real padding blocks kept** | decodes DeepEqual to the plain encode; equals `jpegtran -optimize` tails only when the MCU grid has no padding blocks |

### 6.2 UseThreads: sequential encode (v1, phase 3B)

Eligible: pure sources (RGBA, NRGBA, YCbCr, Gray and the scalar-row types Gray16, Alpha, Alpha16, RGBA64, NRGBA64, CMYK, Paletted, NYCbCrA) with at least 2 bands; At-read images stay serial (read order, panics). Each band (≥ 8 MCU rows, ≥ 250 µs) runs on its own encoder clone: convert, FDCT+quantize, keep MCU 0's blocks and nz maps aside, code MCU 1 onward with `encCodeRaw` (`encCode`, encode_huff.go:112-235, without its four stuffing branches at :154-159, :180-185, :202-207, :221-226) into unstuffed 64-bit words, and record the bit length and last `dc[3]`. The merger, in band order, codes MCU 0 through the unchanged `encCode` with the carried DC predictors, then shift-appends the words through the same 0xFF test and `encPutWordFF` (:243-256); `encFinish` (:260-270) runs once. Bytes equal serial; the merge is O(output), about 1%, and streams. With RestartInterval, interval-aligned bands concatenate.

### 6.3 Progressive encoder (PE1, PE2)

**Pipeline.** Validate options and MaxMemory (store size in int64; "image is too large to encode" also when it exceeds maxInt) → fill the store → per scan: statistics, table generation, DHT/SOS, emit → EOI → one Write. Context is polled per fill band, per scan, and every 64 block rows inside a scan.

**Store.** One int16 store per component in zig-zag order, 128 B per block over the **MCU grid, padding blocks included**, plus the nz bitmap `dct.FDCTQuant` already returns (internal/dct/dispatch.go:52-57; bit 63−zig, ref.go:126-131): 136 B per block. Gray 2.1, 4:2:0 3.2, 4:2:2/4:4:0 4.25, 4:4:4 6.4 B/px; 12 MP 4:2:0 ≈ 38 MB; 65535² at 4:4:4 ≈ 27 GB (computed), hence MaxMemory. Pooled through `bufpool` (fresh 3.7 MB costs about 230 first-touch faults, EST).

**Front end.** `FDCTQuant` writes straight into `&store[k]`.
- `SubsamplingAuto`: `x_enc_strip_gen.go` is **generated** by `_tools/genstrip` from encode_strip.go: `encColor` (:316, MCU loop :367-379), `encPairs` :384, `encPair` :414, `enc420` :456, `encPairYCbCr` :504, `encAvg` :567, `encRow` :610, `encGray` (:712, block loop :744-752) are rewritten mechanically so quantized blocks go to a sink (store, or the 3B raw coder) instead of `encCode`, with a ctx poll per strip. Colour conversion, subsampling, `encQuant` (encode_huff.go:102) and `FDCTQuant` are shared and unchanged, so the coefficients are `jpeg.Encode`'s by construction; a test fails if the generated file is stale; C-E1 checks the result, including that each stored nz bitmap matches its stored values.
- Other samplings: 3A's hand-written `x_enc_strip.go` with the same sink.
- Overflowing coordinates (encode_strip.go:205-210 → `encScanStd`, encode_std.go:133): a store-sink copy in `x_enc_std.go`. At-read sources keep `jpeg.Encode`'s read order (`encStripAt`, encode_std.go:257).
- MEAS (encmap): the fill costs what the baseline's colour conversion plus FDCT cost, 0.91–0.93 ms against 0.88 ms at RGBA q75 960×1280.

**Script** (`jpeg_simple_progression`, jcparam.c:477-555; confirmed on cjpeg and jpegtran output). Three components, 10 scans:

| # | Components | Ss–Se | Ah/Al |
|---|---|---|---|
| 1 | Y, Cb, Cr | 0–0 | 0/1 |
| 2 | Y | 1–5 | 0/2 |
| 3 | Cr | 1–63 | 0/1 |
| 4 | Cb | 1–63 | 0/1 |
| 5 | Y | 6–63 | 0/2 |
| 6 | Y | 1–63 | 2/1 |
| 7 | Y, Cb, Cr | 0–0 | 1/0 |
| 8 | Cr | 1–63 | 1/0 |
| 9 | Cb | 1–63 | 1/0 |
| 10 | Y | 1–63 | 1/0 |

One component, 6 scans: DC 0/1; 1–5 0/2; 6–63 0/2; 1–63 2/1; DC 1/0; 1–63 1/0. A *Gray source with a three-component Subsampling uses the 10-scan script. Both pass the decoder's checks (≤ 100 scans, Ah/Al ≤ 13, Ah = Al+1, coefBits order, ≤ 10 blocks per MCU: 4:2:0's interleaved DC scan has 6). The script is an internal `[]xScan`; a test-only script encoder (same coders, any valid script up to 100 scans and Al ≤ 13) feeds decoder tests.

**Coders** (libjpeg-turbo 3.2.0 jcphuff.c / jchuff.c rules, reproduced byte for byte by the research port):

| Coder | Rule |
|---|---|
| DC first | `c[0] >> Al` (arithmetic shift), difference per component, category ≤ 11 |
| DC refine | one raw bit `(c[0] >> Al) & 1` per block (dummy blocks included); no table, no DHT |
| AC first | one component; `\|c\| >> Al` (toward zero; a value that shifts to 0 is a zero), extra bits v or ~v; ZRL; EOBRUN up to 0x7FFF as EOBn = `n<<4` plus n low bits (n ≤ 14); a pending EOBRUN is emitted before a block's first nonzero coefficient |
| AC refine | EOB = last index whose `\|c\|>>Al` is 1; correction bit `v&1` for already-nonzero values appended to BR; new value: emit EOBRUN, `(r<<4)\|1`, sign bit (1 = positive), BR bits; ZRL only while r > 15 and k ≤ EOB; at block end with r > 0 or BR > 0: EOBRUN++, BE += BR; forced flush when EOBRUN = 0x7FFF or BE > 937 (MAX_CORR_BITS 1000 − 64 + 1); the buffer holds 1000 bits (BE reached 998–1000 in tests) |
| Every scan | resets DC predictors, EOBRUN, BE; ends padded with 1-bits; FF stuffed with 00 |

Two passes per scan: statistics (the same routines with a counting sink, including the forced-flush bookkeeping and the trailing EOBRUN), then emit. Output goes to a per-scan growable buffer whose reserve is checked per block (an AC-refine block plus a BE flush reaches EST about 520 B); `encMaxBlockBytes` (encode_huff.go:80) is untouched.

**Tables.** One `jpeg_gen_optimal_table` (jchuff.c:930-1091) per table per scan: pseudo-symbol 256 with frequency 1 (reserves the all-ones code); ties go to the larger symbol index; Annex K.2 length limiting to 16; huffval sorted by code length *before* limiting, then by symbol; zero-count symbols get no code. DC-first scan: table 0 for Y, table 1 for Cb+Cr (counts merged). AC scans: slot 0 (Y) or 1 (chroma). DC refine: none. The naive O(257²) generator costs MEAS 0.12 ms per image; PE1 writes a sparse version with the same tie rules, checked against a literal test-only port (C-E6). The generator was rewritten in libjpeg-turbo 3.0 beta2, so the byte oracle is pinned to 3.2.0.

**Huge counts.** 3.2.0 searches with the sentinel `v = v2 = 1000000000L` and marks merged nodes `1000000001L` (jchuff.c:982-983, :1007), so a node whose count exceeds 1e9 is never merged again. When that leaves more than one tree, the lengths are over-subscribed or a counted symbol gets none (MEAS, literal Go port: counts {0x00: 5e8, 0x01: 5e8, 0x02: 6e8, 0x11: 6e8} give Kraft sum 1.75; the same histogram ÷1e7 gives 0.875), and libjpeg stops with `JERR_BAD_HUFF_TABLE` (jchuff.c:278-279) or a missing-code error. Such counts are reachable within jpeg.Encode's size limits when MaxMemory is 0: a table counts up to 64 symbols per block, so a noisy gray image above about 1 GP at q≈100, or sequential OptimizeHuffman (Cb and Cr share one AC table) from about 0.5 GP at 4:4:4. Rule: run the 3.2.0 algorithm on int64 counts; if the merge loop ends with more than one tree (fewer than n−1 merges for n nonzero symbols, pseudo-symbol included), halve every count rounding up (nonzero stays nonzero) and rerun. Wherever jpegtran writes a file the tables are its tables; where it fails we write a valid, near-optimal table, which has no byte oracle and needs none.

**Markers.** SOI, DQT as `jpeg.Encode` (writer.go:279-286), `xWriteSOF(0xC2, factors)` (writer.go:289-312 generalised; :307 hard-codes 0x22), then per scan one DHT marker per table the scan needs (per scan component: the DC table in DC-first scans, the AC table in AC scans), SOS with Ta=0 in DC scans and Td=0 in DC-refine and AC scans, entropy data; EOI. No DRI (Q5). Metadata (3b) goes after SOI.

**Dummy blocks.** In interleaved DC scans, MCU blocks beyond a component's ⌈Xi/8⌉×⌈Yi/8⌉ grid are coded as AC 0 and DC = the DC of the previous block of the same component in MCU order (jctrans.c:342-351, as jccoefct.c); DC refine sends that value's bit; statistics include them. Non-interleaved scans code only the grid. In 4:2:0 this affects luma when ⌈W/8⌉ or ⌈H/8⌉ is odd. Without the rule the four odd-size RGBA test files differed from jpegtran in the first DC scan only (MEAS encmap); with it 16/16 match. Invisible: `jpeg.Decode` never reconstructs those blocks (scan.go:422-424, :438-440). It also saves 4.2% of entropy bytes on video-001 (150×103, MEAS).

**Threads (PE2).** (a) Fill: bands of MCU rows for pure sources; each FDCT and conversion is a pure function of its inputs and bands write disjoint store rows. (b) Scans: statistics, table and emit per scan on helpers into private buffers, concatenated in script order. Each scan's bytes are a pure function of the store, its parameters and its own histogram (resets at start, byte-aligned end), so bytes equal serial. Cap about 2.7x on the entropy stage: the final Y refine is about 37% of entropy work (MEAS share, EST cap). Splitting one scan into bands needs an EOBRUN/BE carry replay: phase 4.

**Size** (MEAS against `jpeg.Encode`, encmap/encresearch):

| Image | q50 | q75 | q90 | q100 |
|---|---|---|---|---|
| 960×1280 RGBA | −4.3% | −3.2% | −5.7% | −16.2% |
| 960×1280 gray | −3.8% | −3.3% | −6.0% | −18.6% |

Against `jpegtran -optimize` (sequential optimal tables) progressive is −2.1% at q75 and −4.6% at q90, but larger at q10 (+4.4%) and on small images (video-001, 150×103 RGBA: +1.7% at q75, +6.1% at q50, +21.6% at q10, −0.1% at q90; a 333×257 image of the research, not kept: +0.9%): documented, not "fixed". (The table and these figures are PE1's files, measured after the integration; the research's prototype gave −3.9% for gray q50 and +1.8% for video-001, with no quality recorded.)

**Speed.** MEAS (RGBA q75 960×1280): best scratch prototype 9.73 ms (fill 0.91, statistics 3.64, tables 0.12, emit 5.06) against `jpeg.Encode` 1.50 ms in the same run; `cjpeg -progressive` about 10.6 ms (process time minus about 2.2 ms startup); jpegtran's progressive coding costs about 7.9 ms more than its baseline coding. EST (encmap, not prototyped): 2.5–3.5 ms serial if the coder reaches `encCode`'s per-symbol cost (acc/n/pos in registers, bitmap-driven per-block preparation, correction bits packed into words); no prototype has come within 2.8x of that. What v0.2.0 can promise is PE1's gate, ≤ 9.73 ms serial (about 6.5x `jpeg.Encode`, a little under cjpeg); with PE2's ≥ 1.5x gate, ≤ about 6.5 ms threaded. 3–7 ms serial (1.5–4 ms threaded) is PE3's target, EST with no prototype behind it.

**Licensing.** The coders, the table generator and the dummy-block rule follow libjpeg-turbo 3.2.0 (jcphuff.c, jchuff.c, jctrans.c), and the research port they start from was written from those sources. NOTICE (today: the project's MIT line and Go's BSD license) gains the IJG and libjpeg-turbo notices.

**Edge cases.** Empty bounds: the sequential bytes. Quality clipped as in `Encode`. `NewEncoder` errors: Progressive with RestartInterval, MaxMemory < 0, invalid Quality or Subsampling.

## 7. Exactness contracts and oracles

### 7.1 Decoder

| # | Contract | Oracle | Inputs |
|---|---|---|---|
| C-D1 | Decode and IntoNative with zero Limits: DeepEqual to `jpeg.Decode`, `sameError` | `jpeg.Decode` (same core; checked against image/jpeg by the tolerant compat tests) | corpus (1196), testdata, bench files, 12 MP, the progressive set (§13), `pgRandomJPEG` streams, every truncation and 1-byte corruption of small progressive files |
| C-D2 | Each forked kernel equals its original: same `ok`, bits consumed, block, nz, eobRun; undo restored on failure | the original function | block level (extends `TestDecBlockProgVsExact`); scan level with `pgCompareCoeffs` (coefficients and masks with EOI stripped) |
| C-D3 | Into*, IntoNative, padding, dirty dst | §5.1, §5.2 | v1 matrix plus progressive odd sizes and never-scanned components |
| C-D4 | Limits: C-D1 unless the SOF exceeds MaxPixels (H2) or the H4 estimate exceeds MaxMemory, then `*LimitError` | white-box `makeImg` size counter | limit−1, limit, limit+1 |
| C-D5 | Cancellation: `ctx.Err()` or C-D1's result, nothing else | `countdownCtx` at every poll index, workers included | — |

C-D1 runs over UseThreads off/on × thresholds 0 and default × budget {exhausted, 1, 2, 4, 8} × GOMAXPROCS {1, 2, 4, NumCPU} × readers (bytes, one-byte, chunked) × chaos schedules (§13).

### 7.2 Encoder

| # | Contract | Oracle | Independent of the new code? |
|---|---|---|---|
| C-E0 | Zero options give `jpeg.Encode` bytes; Subsampling options match a test-only reference encoder (stdlib writer generalised, `FDCTQuantRef` internal/dct/ref.go:132) | v1 | yes |
| C-E1 | **Store identity:** every stored nz bitmap equals the bitmap of its stored int16 values (padding blocks included), and the store's blocks (MCU grid, padding included) coded in MCU order by the unchanged drop-in `encCode` with K.3 tables reproduce the sequential encode's entropy data byte for byte, at every kernel level and with purego | drop-in `encCode` | yes: `encCode` reads values only at set nz bits (encode_huff.go:163-190), so equal bytes plus consistent bitmaps imply equal coefficients |
| C-E2 | **Scan bytes:** from the SOF2 marker to EOI, equal to libjpeg-turbo 3.2.0 `jpegtran -copy none -progressive` of the sequential encode wherever jpegtran writes a file (it refuses sides above 65500 pixels, libjpeg's `JPEG_MAX_DIMENSION`, and stops on the histograms of "Huge counts" and of `JERR_HUFF_CLEN_OVERFLOW`, §6.3, §16; there the same rules give a valid file without a byte oracle); the prefix equals the sequential prefix | `testdata/jpegenc/golden.txt`: SHA-256 of the tail per (source, size, quality, subsampling), made once by `_tools/progoracle` (records `jpegtran -version`); a live test runs when `JPEGTURBO_JPEGTRAN` points at a 3.2.x jpegtran and skips other versions | yes |
| C-E3 | **Decode:** image/jpeg (CI toolchains) and `jpeg.Decode` accept the file; inside the bounds the Y/Cb/Cr (Gray) samples equal those of the sequential encode's decode; a white-box decode without EOI gives coefficients equal to the store on every component-grid block and `coefBits[c][z]==1` for every c, z | image/jpeg, `jpeg.Decode`; djpeg locally | yes |
| C-E4 | **Rules:** ≤ 100 scans, Ah/Al ≤ 10 (libjpeg) and ≤ 13 (decoder), single-component AC scans, Annex G order | direct script check plus C-E3 through scan.go:145-180 | yes |
| C-E5 | **Threads:** bytes equal serial | serial | — |
| C-E6 | **Tables:** lengths ≤ 16, Kraft sum < 1, every counted symbol coded, on every histogram; equal to a literal test-only port of 3.2.0 `jpeg_gen_optimal_table` on random and adversarial histograms (incl. length limiting) of at most 254 real symbols (JPEG alphabets have at most 176; with 255 or 256 the UINT8 length counters wrap: 255 equal counts make C read `bits[-1]`, which the port reports as `ErrUndefined`, and 256 give a table without codes) wherever the port's merge completes (always when the total is below 1e9); above that, adversarial cases (total > 1e9, a single count > 1e9) assert the halve-and-rerun rule (§6.3) | test port, plus C-E2 | partly |

The research port was byte-identical to jpegtran 3.2.0 in 207/207 runs (87 without restart: 29 inputs × plain/optimize/progressive; 120 with restart), on real, synthetic and crafted inputs (BE > 937 flushes up to 1541 times, EOBRUN 0x7FFF flushes, ZRL with buffered bits, forced length limiting).

### 7.3 What could diverge silently, and what catches it

| Risk | Silent because | Caught by |
|---|---|---|
| A fork misses a later fix to its original (the next stdlib port) | the fork passes its own tests | G6 hashes; C-D2 differential fuzzing |
| The pipeline always falls back | every equality test still passes | G7 counters asserted in tests and printed by benchmarks |
| Pipeline races or ordering bugs | rare schedules | `-race` over the matrix; chaos mode; `-count` stress |
| The record pass accepts what serial rejects | success where `jpeg.Decode` fails | the record pass *is* the drop-in marker loop and `processSOS` (L2); any record error reruns serially |
| DQT redefined after the last scan | the pipeline reconstructs early | reconstruction waits for EOI and the final `decQuant`; generator cases with DQT after the scans |
| Dirty reused buffers (padding, never-scanned planes, masks, coefBits) | differs only outside the bounds or in rare files | 0xA5 dirty-dst A→B→A tests on progressive odd sizes and missing components; the reset list (§5.1) |
| Encoder dummy-block policy, EOBRUN/BE flushes, table generator | the file still decodes | C-E2 on odd sizes (333×211, 150×103, 1..70), C-E6 |
| Kernel level differences in the store fill | `FDCTQuant` per level | C-E1 at every level, purego, Rosetta go/sse41/avx2 |

## 8. Progressive decoding in jpegdec

### 8.1 Where the time goes (MEAS)

| Input | std | jpeg | libjpeg-turbo | std/jpeg | ljt/jpeg |
|---|---|---|---|---|---|
| c960_p420 (960×1280, default script) | 12.82 ms | 4.42 ms | 6.29 ms | 2.90 | 1.42 |
| c12_p420 (4000×3000) | 107.37 | 36.52 | 49.43 | 2.94 | 1.35 |
| c12_p444 | 162.75 | 49.97 | 67.95 | 3.26 | 1.36 |
| c12_pgray | 86.94 | 31.42 | 42.50 | 2.77 | 1.35 |
| c12_p420spec (spectral only) | 63.19 | 17.43 | 16.72 | 3.63 | 0.96 |

Source: profile research; Go columns median of 6 rotated rounds, `bytes.Reader` decode per iteration; libjpeg-turbo median of 3 tjbench 3.2.0 `-yuv -nowrite` runs (progprof/results/tjbench.txt). Stage split (stage timers, NEON, warm): AC refine 62% (c960_p420) and 55.5% (c12_p420), AC first 14–16%, DC scans 7–13%, final reconstruction 11.9% (c960_p420) and 13.7% (c12_p420) (12.2–14.5% in decresearch), 15.6–16.0% for p444, 10.0–11.5% for gray, 25–29% for spectral-only files (stage_neon_960.txt, stage_neon_12.txt), allocation 1.3–4.8%. AC refine runs at about 10 ns per symbol, a serial chain symbol → run → position. sample(1) puts madvise at 0.1% (pprof's 6–10% is an artefact). Coefficients take 256 B per block plus 8 B of mask: 72.2 + 2.3 MB at 12 MP 4:2:0, peak RSS 100.5 MB cold; the first decode in a process costs +15%, almost all page faults.

### 8.2 Ranked techniques (all exact; only jpegdec reaches them)

| # | Technique | Exactness | Gain | Track |
|---|---|---|---|---|
| D1 | Buffer reuse: coefficients, masks, planes via H4/H5, cleared to what a fresh allocation gives | identical code on an identical initial state | MEAS (P5, 5 rounds): −2.3% c960_p420, −4.6% c12_p420, −5.5% pgray, −1.3..−2.3% baseline; removes the +15% first-decode cost | 1A |
| D2 | Parallel final pass: `xReconRows(c, by0, by1)` (scan.go:411-447 restricted to rows) over (component, band) items with the EOI `decQuant` | per block a pure function of (coefficients, table) writing disjoint pixels; same functions and tables | MEAS (P6, 4 goroutines, no thresholds, medians of 4): 1.08–1.15x with successive approximation and 1.27x spectral-only at 12 MP; 1.09x / 1.21x at 960×1280, which §9's EST thresholds (≥ 1 ms reconstruction; 0.4–1.0 ms measured there) keep serial unless 1E lowers them | 1D |
| D3a | `xBlockACRefine`: branch-light select of the (r+1)-th zero for r < 4, replacing decode_progressive.go:322-327 | same index (pure function of zeros, r); same bits and writes | MEAS −4.95% geomean (benchstat n=10; −4.6..−5.4%). **Dropped in phase 1** (§8.3): −2.22..−2.92% geomean over the 9 files of the progressive bench set on M5 Pro (4 code placements × 10 rotated rounds; −2.64..−2.82% in an earlier run), against −8.53..−8.87% for D3b alone | PD1 |
| D3b | `xScanProg`: incremental bx/by (no `%`, `/`, decode_scan.go:325-331, as `decScanSeq` :119-123 already does), row loop with bulk EOB skip for non-interleaved AC-first scans without DRI, inlined DC refine | same visiting order, skip rule (:332), reads and writes | MEAS D3a + incremental addressing + inline DC refine: −10.0% geomean (−8.5..−11.3%); row loop with bulk skip (P4) alone −3.9..−9.6%. **Kept in phase 1:** −8.53..−8.87% against `decScanProg` over the 9 files of the bench set (4 placements × 10 rounds, M5 Pro), and the Decoder −11.1..−12.0% against `jpeg.Decode`, no file slower | PD1 |
| D3c | Deferred-apply AC refine (P2k): parse all symbols of a block, take each run of correction bits with one shift (k = stop − zig − r), apply at the end; kept only if ≥ 3% on top of D3a+D3b | same bits in the same order; on failure the block is untouched, which is the state the core's undo restores | MEAS alone −1.3..−3.5%; with P4 −7.3..−12.6%. **Dropped in phase 1** (§8.3): +0.61% on top of D3a+D3b, within the 5.04% spread of code placements; two 150×103 inputs 14% and 16% slower | PD1 |
| D4 | Scan pipeline by block row with overlapped reconstruction (UseThreads) | §8.4 | MEAS prototype 2.25–2.78x; planning 1.8–2.3x vs `jpeg.Decode` at GOMAXPROCS ≥ 4 (3 helpers plus the caller), 1.3–1.6x at GOMAXPROCS 2 (1 helper) | PD2 |

Stacking, single thread (EST, from measured parts not measured together, which overlap): D3 −10..−15% against `jpeg.Decode`; with D1 warm −12..−18%. Measured and rejected: P2 deferred corrections with popcount (+4..+14% slower), with SWAR select64 (+13..+23% slower): anything that lengthens the per-symbol chain loses.

### 8.3 Serial forks (PD1)

`x_prog_kern.go` holds `xScanProg` (a copy of `decScanProg`, decode_scan.go:233-408, with D3b and an optional per-row publish/wait pair that is nil in serial mode and checked once per row). The planned `xBlockACRefine` (a copy of decode_progressive.go:227-397 with D3a, D3c) is not there: both techniques missed the kill criterion below and were dropped in phase 1. Everything else is called unchanged: `decBlockDCFirst`, `decBlockACFirst`, `decBlockACRefine`, `decBlockDCRefine` (when no bits are buffered), `decBlockExact`, `decProcessRST`, `decLoad8`/`decRefill`, `DequantIDCTStore`, `reconstructBlock`; the mask setup and invalidation (:291-306, :361-378) and the RST logic with std's count (:388-401) are kept line for line.

- **D3a** (dropped) computes z1..z3 by clearing the lowest bit three times, picks `[zeros, z1, z2, z3][r]` for r < 4 and loops from z3 for r ≥ 4. Test: every mask with ≤ 3 clear bits × every r, plus 10⁸ random pairs, including r ≥ popcount (both give 0).
- **D3b inline DC refine:** `if br.nbits != 0 { b[0] |= delta & -int32(br.acc>>63); br.acc <<= 1; br.nbits-- } else { decBlockDCRefine }`: same bit, same `|= delta`.
- **D3b row loop:** only when nComp == 1 and ri == 0 (no MCU count is observable); same (bx, by) raster sequence of the `mxx·hi` grid, same skip rule with luma dimensions. Bulk skip only in AC-first scans with `fast`: blocks inside a first-scan EOB run are untouched (:351-354), so n decrements equal one subtraction of min(eobRun, blocks left in the row). Refinement scans keep per-block calls (blocks inside a run still get correction bits).
- **G6** stores, in `x_prog_fork_test.go`, the SHA-256 of each original's `go/printer`-normalised FuncDecl (`decScanProg`, `decBlockDCRefine`; `decBlockACRefine` went with D3a); a change to an original fails the test until the fork is reviewed and the hash updated. `make gates` runs it with the other sentinels of the copies of the core that phase 1 added: `TestXBandsForkSentinel` (the loop of `reconstructProgressiveImage` in `xReconRows`), `TestXForkSums` (`convertToRGB`, `applyBlack` and `makeImg`, which the output's row converters and `placeImage` copy) and `TestGenStripFresh` (the strip encoders that `_tools/genstrip` generates from `encode_strip.go` and `encode_std.go`); G6 passes when each of the four does.
- **Kill criterion:** each of D3a, D3b, D3c must gain ≥ 3% geomean on M5 over the progressive bench set (benchstat, 10 rounds) or it is dropped; no file may be slower than `jpeg.Decode` by more than 1%. Phase 1 kept D3b and dropped D3a and D3c (§16, phase 1 deviations).

### 8.4 Scan pipeline (PD2): algorithm and proof sketch

**1. Record pass.** Chosen at the first progressive SOS (H6) when UseThreads is set and the frame is at or above the threshold. The drop-in marker loop (reader.go:578-692) runs on the in-memory input with H6 in record mode. `processSOS` runs unchanged up to H6: scan cap, header checks, coefBits, `makeImg`, coefficient allocation, eobRun reset, all in stream order. For each scan k, H6 then:
- allocates `decNZ[ci]` with `decNZValid[ci]=true` for the AC-scanned component (as decode_scan.go:296-299 would), so all allocation precedes the workers;
- declines (serial for the whole decode) if the scan would start with `fast == false` statically (decode_scan.go:262-275);
- records the scan parameters, `ri`, the start offset s_k (logical reader position after the SOS header: slice offset − (`bytes.j` − `bytes.i`)), and a snapshot of its Huffman tables: deep copies that own freshly built LUTs (a plain copy would share `decLUT`; the prototype raced in `decBuildLUT`/`decFillLUT` until it prebuilt them). Snapshots are shared between scans until a DHT redefines the table: about 1 KB plus a 4 KB LUT per table version;
- advances to m_k = skip(s_k): one byte past a non-FF byte, two bytes past `FF 00` and `FF D0..D7`, stopping at any other FF. Those are the marker loop's own transitions (reader.go:584-628: extraneous bytes shift the 2-byte window, `FF 00` is extraneous, RSTs are ignored). Word-at-a-time, MEAS 9–31 µs per file for a comparable prescan (under 0.5%);
- repositions the core reader at m_k (bytes and bits reset) and returns; the unchanged loop processes DHT, DQT, DRI, APPn, COM and the next SOS. The pass ends at EOI with the final `decQuant`.

Any record-pass error → serial run (§8.3 kernels), whose result is returned: serial would have met an earlier entropy error first.

**2. Run (H7, at EOI).** Helpers are acquired with `TryAcquire`; the caller is also a worker. Scans are claimed in stream order through an atomic counter. Scan k runs `xScanProg` on a private decoder copy (own `bytes`, `bits`, `eobRun`, `decUndo`; about 15 KB) reading `data[s_k:]` to the **end of the input**, never cut at m_k, so refills, safe-byte rules and errors are serial's. It publishes per component the block rows it has passed (an atomic counter per scan and component, padding rows included; per MCU row for interleaved scans).
- **Chains.** Per component: the AC scans in stream order, and the DC scans in stream order. Before block row r of component c, scan k waits until its predecessor in c's chain has passed row r. An interleaved DC scan's MCU row `my` waits on rows vi·my .. vi·my+vi−1 of each component.
- **Reconstruction.** Band b of component c (8 block rows, EST) is claimed once every scan touching c has passed b; `xReconRows` with the final `decQuant`. Flex images reconstruct serially.
- **Waits.** Spin briefly, then park on a per-scan event (the prototype only spun). Helper panics: the worker sets `stop`, publishes "done" and re-panics; the caller joins all, then re-raises via `Task.Wait`.
- **Budget exhausted at EOI:** the caller runs the recorded scans in stream order alone, still verified.

**3. Verify or rerun.** After its scan, a worker applies `readFull`'s unread rule (reader.go:295-302) to get its resume offset r_k and checks skip(r_k) == m_k. The result is accepted only if every scan verified, none failed or was cancelled, and none cleared a mask (decode_scan.go:300-302 at setup, whether from static `fast == false` or a failed `br.load` at :288; or :371-377 mid-scan). Otherwise all workers stop, coefficient and mask buffers are cleared to their fresh state, and the decode reruns serially, which returns `jpeg.Decode`'s exact image or error. Cost: about 2x CPU, on broken files only (the 100-scan cap bounds it).

**Lemmas.**
- **L1 (scan locality).** By scan.go:200-205, scan k is a function of the bytes from s_k, its tables, `ri`, the frame, and the coefficients and masks of each block at the moment it is visited. `fast` versus the exact path changes speed only (the invariant `pgCompareCoeffs` tests).
- **L2 (record = serial headers).** Between scans serial executes exactly the drop-in code the record pass executed, on the same bytes, from m_k: skip(r_k) == m_k means serial reaches m_k from the worker's real end state through state-free transitions of the marker loop. Stale `bits` never matter there (`readFull` reads them only while `nUnreadable != 0`). Decoder state other than the scans' own (tables, quant, ri, coefBits, nScans, frame) is not modified by scans. LUT validity affects speed only.
- **L3 (disjointness and order).** DC scans write only `b[0]`; AC scans only `b[1..63]` and the component's nz; same-kind scans of a component are chained per row through `sync/atomic` counters (happens-before). Each word of each block sees the serial sequence of writes; there is no data race (checked by `-race`).
- **L4 (all-or-nothing).** `jpeg.Decode` returns no partial image; the pipeline returns only verified successes; everything else comes from the serial run. Hence C-D1.
- **L5 (progress).** Scan k waits only on scans claimed before it, which are running or done; failures set `stop` and every waiter exits. No deadlock for any budget ≥ 0.

**Measured, and how far to trust it.** Prototype (decresearch `x_pipe.go`; median of 60 runs; serial path already with D3a+D3b; excluding allocation and the record pass; spinning waits):

| File | Serial (prototype) | Pipeline GOMAXPROCS 15 | 4 | 2 |
|---|---|---|---|---|
| p420 960×1280 | 3.90 ms | 1.73 ms (2.25x) | 2.26x | 1.80x |
| p420 1920×2560 | 12.25 ms | 4.40 ms (2.78x) | 2.50x | 1.82x |
| p444 960×1280 | 6.58 ms | 2.40 ms (2.75x) | 2.44x | 1.35x |
| gray 1920×2560 | 10.35 ms | 4.06 ms (2.55x) | 2.33x | 1.49x |
| p444 / gray with DRI | — | 2.74x / 2.55x | — | — |

Output DeepEqual on all 6 files; `go test -race` clean at GOMAXPROCS 4. CPU: +29..+47% at GOMAXPROCS 4, +46..+61% at 8–15 (spinning). `jpeg.Decode` on the 960×1280 file takes about 4.43 ms, so "3.90 ms" is not today's figure. All six files are jpegtran default scripts with dimensions that are multiples of 16 (no edge padding), M5 only (P and E cores), no x86. The prototype ran one goroutine per scan with no budget, so its GOMAXPROCS N compares with N workers here (`Limit()` = N−1 helpers plus the caller). Ratios are those printed from unrounded times (pipe2.txt: p444 6.579/2.397 ms, printed 2.75x). Planning: 1.8–2.3x against `jpeg.Decode` at GOMAXPROCS ≥ 4, 1.3–1.6x at GOMAXPROCS 2. Ceiling: the luma AC chain (four serial scans; the final Y refine is about 30% of serial time at 12 MP) and memory bandwidth.

**Patent note.** PD2 was dropped on 2026-12-20 (§16, Decisions). The research found US9936213B2 and US10313695B2 ("Parallel decode of a progressive JPEG bitstream"); its reading is that claim 1 needs a user-selected region of interest rendered at higher quality, which jpegdec does not do. That is not a legal conclusion (Q2). PD2 lives in `x_prog_record.go`/`x_prog_pipe.go` with its own knob and stubs, so dropping it touches neither D1–D3 nor the API.

**Kill criterion.** ≥ 1.3x on the 960×1280 progressive bench file at GOMAXPROCS 4 with CPU ≤ +60%, zero fallbacks on libjpeg and jpegenc files (G7), else drop.

### 8.5 Not in v2

| Item | Gain | Where |
|---|---|---|
| int16 coefficients with an exact widening rerun (a DC prediction can grow without bound on hostile input) | EST peak RSS 100 → about 64 MB at 12 MP 4:2:0; speed EST 0–10% | phase 4 |
| Dense DC plane for DC scans (DC refine runs 11.9 ns/block at 12 MP vs 6.0 at 960: cache misses; the exact path must use the plane too) | EST −4..−8% at 12 MP | phase 4 |
| RST-interval parallelism inside a progressive scan | rare; blocked for components sampled above 1x1 (luma in 4:2:0, 4:2:2, 4:4:0) by §2's restart counting | phase 4 |
| Bulk correction-bit reads, up-front unstuffing, PDEP select | EST 1–3% each | phase 4 if asked |

Excluded (they change results or errors): every new non-goal of §1; int16 without the widening rerun; dropping the exact fallback or the safe refill rules; using pre-EOI quant tables without verification; pipelining without the end-offset check and serial rerun.

## 9. Threading, memory, limits, context

**Budget.** `internal/workers` ported from go-webp v2.1.0: `Limit()` = GOMAXPROCS−1 re-read per call (workers.go:54), `SetLimitForTest` :63, `TryAcquire` never blocks (:101), `Release` :115, a nil `Spawn` (:147) means the caller works, `Task.Wait` (:184) re-raises `*PanicError`, `ErrGoexit`, hand-off helpers; `handOff` from internal/vp8/threads.go:174-179. `internal/bufpool` from v2.1.0 (SetFinalizer GC hook 0a1e4fa, `GCTrims()`, `DefaultLimit` 256 MiB on 64-bit). jpegdec and jpegenc share one budget, separate from go-webp's (documented); no exported knob.

**Thresholds** (`x_knobs.go`; all 0 in tests; values EST, calibrated in 1E on M5):

| Stage | Start |
|---|---|
| any fan-out | ≥ 1 ms total, ≥ 250 µs per helper |
| sequential pipeline | ≥ 16 384 blocks (≈ 0.7 MP at 4:2:0) |
| RST groups | ≥ 4 intervals |
| conversion | ≥ 64 rows per band |
| progressive scan pipeline | progressive, ≥ 2 scans, ≥ 16 384 blocks (960×1280 4:2:0 has 28 800) |
| progressive final-pass bands (D2) | ≥ 1 ms estimated reconstruction, bands of 8 block rows (keeps 960×1280 files, 0.4–1.0 ms, serial although P6 measured 1.09–1.21x there without thresholds; 1E tests lower values) |
| sequential encoder bands | ≥ 2 bands of ≥ 8 MCU rows, ≥ 2 ms |
| progressive encoder | fill: ≥ 2 bands of ≥ 8 MCU rows, pure source; scans: ≥ 1 ms estimated entropy work |

**Memory.** Decoder: the input copy (none with NewDecoderBytes); planes; 264 B per progressive block; with D4 the table snapshots (≤ about 1 MB at 100 scans, EST), per-worker decoder copies (15 KB) and counters. A reusing Decoder retains about 75 MB at 12 MP 4:2:0 (EST): `Reset` keeps it, dropping the Decoder frees it. Encoder: the progressive store (§6.3) plus the output.

**Context.** ctx must be non-nil (every public `*Context` function and method of both packages panics on a nil one, with a message that says so, before anything else); `Done()==nil` means no checks; an already-done ctx returns before reading r, after the checks of the options (and an Encoder's `ErrReleased`). Polled in every `xSliceReader.Read` (each 4 KB of input consumed, every mode and every pipeline worker; `Read` returns `(0, err)` because `fill()` drops errors when n > 0, reader.go:211-213), per pipeline batch, per group, band or scan claim; workers also watch an atomic `stop` per published row (set via `context.AfterFunc`). Encoder: per strip or fill band, per scan, every 64 block rows inside a scan, per merge. `ctx.Err()` is returned unwrapped after helpers exit; an observed cancellation wins over errors it caused.

**Limits.** MaxPixels after `processSOF` (H2, reader.go:650; a 65535² header allocates under 1 KB). MaxMemory inside the first `makeImg` (H4, scan.go:188-190). No check runs before `processSOS`. A value equal to the limit passes.

**Errors.** jpegdec: §5.4. jpegenc: `ErrOptions`-wrapped option errors, `ErrReleased`, `ErrMemoryLimit`, writer errors, and `jpeg.Encode`'s "image is too large to encode".

## 10. Internal changes

### 10.1 Phase 0 (re-validated against 01774b0)

1. **Error variables** (own commit; Q3): `var errMissingFF00 error = FormatError(…)` (reader.go:251), likewise `errShortHuffmanData` (huffman.go:50). Same values; no 16 B boxing per scan end or RST. MEAS: 444q92 200 → 9 allocations, 422q92rst 49 → 9, progressive 21 → 15, 420q75 11 → 9, in `jpeg` too. G1 is waived for their returners; G2 applies.
2. **Move.** `git mv` reader, scan, huffman, decode_*, dct, writer, encode_* and **all 27 white-box test files** (including compat_test.go, scanfix_test.go, decode_reads_test.go, concurrent_test.go, fuzz tests, decode_proggen_test.go) to `internal/jpeg`; testdata paths become `../../testdata`; the Makefile `fuzz`, `levels`, `cover` targets, ci.yml steps and the coverage package list (floor 90%) follow. `jpeg/jpeg.go` keeps the aliases (FormatError, UnsupportedError), declares Options and Reader as image/jpeg does (§3), DefaultQuality, one-line Decode/DecodeConfig/Encode wrappers and `RegisterFormat` (`init`, reader.go:876-878). `example_test.go` and `jpeg/internal/registertest` stay; a black-box test covers registration and the wrappers. `decKeepEOBRun`/`decKeptEOBRun` (reader.go:185-192) move as they are; deleting them after CI's floor is go1.27.6 is a separate commit that re-baselines G1 for `processSOS` only.
3. **Scaffolding.** Hooks H1–H8 (§10.2), the `layout()` split of `makeImg` (pure: returns the geometry, flex and the ratio; `makeImg` still sets `d.flex`), `x_ext.go`, `x_knobs.go`, the reset list (§5.1), and the stub contract (§15) so each track ships alone. `BenchmarkDecodeReuse` uses `layout()` (today it skips progressive, flex and 4-component files, decode_bench_test.go:57).
4. **Gates.** `_tools/gates` (G1 three targets, G4, G5, G6 and G7 skeletons), `make rosetta`, G2 on M5.

### 10.2 Decoder hooks (nil-guarded; none per block or MCU row)

| # | Where (01774b0) | Change | Runs per |
|---|---|---|---|
| H1 | decoder struct, reader.go:115-193 | `ext xHooks`, an interface (methods sof, sos, makeImg, coeffs, scan, reconstruct, output) assigned only in `NewXDecoder`: 15 208 B (≤ 16 384, same size class). Every hook below calls through it, never through a concrete type (§3) | — |
| H2 | reader.go:650, after `processSOF` | `if err == nil && d.ext != nil { err = d.ext.sof(d) }`: MaxPixels | SOF |
| H3 | `case sosMarker`, reader.go:666-670, before `processSOS` | `if d.ext != nil { if stop, err := d.ext.sos(d); stop \|\| err != nil { return nil, err } }`: header stop for GetFeatures only. `sos` first returns `FormatError("missing SOF marker")` when `d.nComp == 0` (processSOS's first check, scan.go:63-64; DecodeConfig fails the same way, reader.go:873), then fills Features from width, height, nComp, comp h/v, progressive, ri, JFIF/Adobe state, and flex and the ratio from a pure `layout()` (`d.flex` is set only inside `makeImg`, scan.go:29/:47, after H3); no limit check | SOS |
| H4 | `makeImg` scan.go:14-59, call :188-190 | `layout()` + allocation; `d.ext.makeImg` checks MaxMemory and places planes into dst | image |
| H5 | scan.go:191-198 (`make` at :195) | `d.ext.coeffs(ci, n)` returns a cleared buffer, clears `decNZ[ci]`, sets `decNZValid[ci]=true` | component |
| H6 | scan.go:206-209, after coefBits (:157-180) and the eobRun reset (:200-205) | `if d.ext != nil { return d.ext.scan(d, …) }`. Sequential: RST groups, pipeline or the core loop. Progressive: `progRecord` or `scanProg` | scan |
| H7 | reader.go:695-699 | `d.ext.reconstruct(d)`: `progRun`, else D2 bands, else the core pass | image |
| H8 | reader.go:700-711 | `if d.ext != nil { return d.ext.output(d) }` | image |

G1 list (all present at 01774b0): `decBlockSeq` decode_huffman.go:390, `decodeHuffman` huffman.go:203, `decBlockExact` scan.go:241, `decScanSeq` decode_scan.go:52, `decScanProg` decode_scan.go:233, decode_progressive.go (:52, :92, :115, :206, :227), `reconstructProgressiveImage` scan.go:411, `reconstructBlock` scan.go:451, `dct.DequantIDCTStore` internal/dct/dispatch.go:38. The baseline is HEAD at phase 0 (post-CVE), not 8ebae17. `processSOS` and `decode` may differ only by the hook branches.

### 10.3 Encoder

No drop-in encoder file changes after phase 0. `SubsamplingAuto` without threads, Progressive or 3b options calls the core `Encode`. `x_enc.go` copies `Encode`'s front end with its own pool (`encPool`'s quality cache, writer.go:222/:401-424, is never poisoned), `xWriteSOF(marker, factors)`, `xWriteDHT(class, id, spec)`, `xWriteSOS(scan)`, DRI after DHT and metadata after SOI. `encBuildHuff` (encode_huff.go:52) gains a spec-taking variant (`encHuffOf`) for optimal tables; it runs only at init and is not on the G1 list. 3D's sequential OptimizeHuffman uses a copy of `encCode` that takes a table pointer (:137 hard-codes the global tables) and PE1's store and generator. Reused unchanged: `dct.FDCTQuant`, `Quant.Init`, all ycc kernels, the strip fillers, `huffmanSpec` and `huffmanLUT.init` (writer.go:162), `encPutWordFF`, `encFinish`, `encByte`, `encStart`/`drain`/`flush`/`writeMarkerHeader`/`writeDQT`, the quality formula. Append uses an `appendWriter` in `encOutWriter` mode (encode_out.go:59).

## 11. Drop-in gates (phase 0 and every change to shared code)

- **G1** per-function TEXT diff of `-gcflags=-S` (package path normalised) for §10.2's list plus `encCode`, `encColor`, `encPair*`, `encQuant`, `encGray`, and a `-m=2` diff, for GOARCH=arm64 and amd64 at GOAMD64=v1 and v3 (cross-compiled; no amd64 machine needed).
- **G2** no benchstat median regression ≥ 1% at p < 0.05, 10 rotated rounds, quiet machine: M5 NEON and purego (`JPEG_TURBO_LEVEL=go` does nothing on arm64; benchmarks/turbo/level.go:50-52); CompatDecode/Encode, DecodeBaseline/Progressive/Reuse, DecEntropy, DecSmall, EncEntropy, EncTypes, EncSmall, EncodeRGBA/YCbCr. amd64 legs wait for hardware (Q7); G1's identical text leaves only alignment effects as residual risk. Phase 0 (its commits against 435f5e4, review of 2026-12-16): **not met**, so not recorded as passed. Pooled rounds (n = 20–32), NEON: DecEntropy 444_1750x697 fast +2.10% (+2.92% and +1.94% in single passes of 10 rounds), DecEntropy 420q75 fast +2.41% (p = 0.043), CompatDecode 444_1750x697 +2.06%, DecodeReuse 444_1750x697 +1.17%, FacadeDecode gray +1.07%; purego: CompatDecode 444_1750x697 +1.97%, DecodeReuse 444_1750x697 +1.94%, FacadeDecode gray +1.35%, DecSmall video150 +1.18%. What points at code placement rather than code: G1 found `decBlockSeq`'s text identical, and DecEntropy's exact variant did not move while the fast one did; `decBlockSeq` (1488 B in both) starts on a 64-byte boundary in the base's test binary and 16 bytes past one in phase 0's (`go tool nm`), and the per-commit run showed no DecEntropy change after the error variables (offset 0) or after the move and the `layout()` split (offset 32); and purego DecSmall video150 was +9.88% after the move, which changes no code, and within noise again after the next commit. The verifier notes that NEON rounds 1–2 may have overlapped a test run that did not hold the machine lock. Waived for alignment: the user accepted Q9's recommendation on 2026-12-17.
- **G3** full suite, corpus DeepEqual, `TestEncAllocs` 0, no allocation count rises, `go doc -short ./jpeg` lists the same identifiers, and `make rosetta`: GOARCH=amd64 tests under Rosetta 2 at `JPEG_TURBO_LEVEL` go and sse41, and at avx2 with `ROSETTA_ADVERTISE_AVX=1` (MEAS: ok, about 20 s per level for ./jpeg at phase 0; at the end of phase 1, 48–53 s per level for internal/jpeg, 12–16 s for jpegdec, whose tests now follow `JPEG_TURBO_LEVEL` as jpegenc's do, and 210 s for the four legs with `-short`; a GOAMD64=v3 binary starts only with that variable). AVX-512 stays with CI's levels job (ci.yml:386-415).
- **G4** `unsafe.Sizeof(decoder{}) ≤ 16384` (15 208 with H1's interface field).
- **G5** a drop-in-only binary has no `x`/`ext`-prefixed internal/jpeg symbols (`go tool nm`, both architectures) and stays within 0.5% of 2 485 266 B (arm64) / 2 654 160 B (amd64) for the decode+encode program. It runs from phase 0, when the stubs already exist, so a hook that calls a concrete `*extState` method directly fails at once. Since the phase 0 review the budget applies to the content of `-trimpath` builds that reach the checkout through a link of fixed name: the file names and the replace path in a default build made the growth depend on the checkouts' paths (about 24 B per character), and the sizes above (default flags) are a reference line only. It also fails on generated equality or hash functions (`type:.eq.*`, `type:.hash.*`) that the base's program lacks: xHooks' descriptor is in every program and reached `xScan`'s `==` (`type:.eq.M20K4M32`), which `xScan`'s `_ [0]func()` field now removes. Phase 0: content +6104 B (arm64), +7521 B (amd64), against budgets of 12 426 B and 13 270 B (go1.27.1; the same content with a patched go1.27.1). Since the phase 1 review it also compares every symbol of the module in the program (`go tool nm` of the builds without inlining in the codec, package paths normalised) with the base's program built the same way, and fails on a name the base lacks other than those of `g5NewSymbols` (`(*decoder).layout`, step 3 of phase 0): the prefix check sees only `internal/jpeg` and only the names that follow the convention, and the verifier's two mutants, a dynamic initializer in `internal/workers` and one named `bandProcs` in `x_bands.go`, passed it (content +7520 B and +7680 B on arm64, within the budget). Both now fail (`workers..inittask`, `workers.init`, `workers.numCPU`; `jpeg.bandProcs`, `workers.Limit`, `workers.limit`); the control builds must show new symbols (84 at the end of phase 1).
- **G6 (new)** fork sentinel hashes (§8.3).
- **G7 (new)** fast-path coverage: test-only counters for pipeline success and each fallback reason, D2 bands, progressive and threaded encoder paths; tests assert them (zero fallbacks and every file pipelined on the clean progressive set at thresholds 0 with ≥ 1 helper; fallbacks at least as frequent as `jpeg.Decode` errors on the mutated set), benchmarks print them.

## 12. New kernels

Each kernel has a scalar Go Ref (its definition) plus Go (purego/generic), NEON, SSE4.1, AVX2 versions in new files, dispatched by row length like `kernelLevel` (ycc_amd64.go:63-73). AVX-512 variants are written once an AVX-512 machine can run them (Q7); until then the AVX-512 level dispatches the AVX2 variant of new kernels.

**Decode (phase 2):** `YCbCrToRGBA` (4:4:4 and flex; 4:4:0 with chroma row y>>1), `YCbCrToRGBAH2` (chroma at i>>1: 4:2:2, 4:2:0), `GrayToRGBA`, and `FancyH2V1`, `FancyH2V2(near, far)`, `FancyH1V2` feeding `YCbCrToRGBA`. Arithmetic is `color.YCbCrToRGB` in 32-bit lanes: yy = y·0x10101, r = yy+91881·cr′, g = yy−22554·cb′−46802·cr′, b = yy+116130·cb′; x<0 → 0, x≥2²⁴ → 255, else x>>16. int16 splits for PMADDWD/SMLAL: 91881 = 2¹⁶+26345, 116130 = 2¹⁷−14942, 46802 = 2¹⁶−18734. NEON `SQSHRUN #16`+`UQXTN` and x86 `PSRAD`+`PACKSSDW`+`PACKUSWB` reproduce the clamp. VPDPWSSD only with AVX512_VNNI (as ycc's existing kernels, ycc_amd64.go:48-58).

**Fancy Ref** (libjpeg-turbo 3.x jdsample.c, revision cited):
- h2v1: out[2i] = (3c[i]+c[i−1]+1)>>2, out[2i+1] = (3c[i]+c[i+1]+2)>>2; out[0] = c[0], out[2n−1] = c[n−1].
- h2v2: s[i] = 3·near[i]+far[i] (far: row above for the upper output row, below for the lower; edge rows are their own neighbours); out[2i] = (3s[i]+s[i−1]+8)>>4, out[2i+1] = (3s[i]+s[i+1]+7)>>4; out[0] = (4s[0]+8)>>4, out[2n−1] = (4s[n−1]+7)>>4.
- h1v2: (3·near+far+1)>>2 upper row, +2 lower row.

**Encode (phase 3):** `RGBAToY`/`NRGBAToY` (= Y of `RGBAToYCbCrRef`), `RGBAToYCbCr422` (= 4:4:4 then `Downsample2x2(row,row)`), `Avg2Rows` (PAVGB/URHADD, = `encAvg`).

**Progressive encode prepare (PE3, optional):** per block and band, from contiguous zig-zag int16: `|c|>>Al`, the nonzero, newly-nonzero (== 1) and correction (> 1) bitmaps. Ref, Go, NEON, SSE4.1/AVX2 (PABSW/PSRAW/PMOVMSKB). Adopted only if it cuts ≥ 15% of serial progressive encode time (libjpeg-turbo has SIMD for the same step). Progressive decoding gets no new assembly in v2.

**Phase 4:** `DequantIDCT{4,2,1}Store`; 1×1 must equal clamp(((dc·q0+4)>>3)+128) where it does not wrap.

**Tests:** `YCbCrToRGBA` on all 2²⁴ triples at every level (sampled under race); h2v1 on all 2¹⁶ (c, neighbour) pairs plus n = 1..3; h2v2 on all (near, far) pairs and all s pairs in [0,1020]²; prepare kernels on random and extremal blocks × every Al; lengths 0..300 × offsets 0..63 with guard pages; `JPEG_TURBO_LEVEL` differential runs and `FuzzLevelKernels`.

## 13. Tests and fuzzing

| Feature | Oracle and matrix |
|---|---|
| Decode, GetFeatures | C-D1 over testdata, the 1196-file corpus (base/opt/prog/progrst/rst1/rst3/scansN per sampling), bench files, every truncation and 1-byte corruption of small files; every level and purego. GetFeatures against `jpeg.DecodeConfig` (Width/Height/ColorModel) and `jpeg.Decode`'s errors on truncations before SOS; SOI+DHT+SOS without SOF fails like both ("missing SOF marker"); Flex and Ratio on flex files (Cb ≠ Cr sampling, luma below the maximum factors). |
| Progressive decode set (`_tools/gencorpus` + jpegtran; committed when small, generated otherwise) | samplings 444, 422, 420, 440, 411, 410, gray, flex, CMYK/YCCK × odd sizes 1..70 and 257×131 × scripts: libjpeg default, spectral-only, deep SA up to Al = 13 (test encoder), per-component DC scans, jpgcrush-like `-scans` files; DQT after the last scan; DHT between scans; DRI on 4:4:4 and gray (must decode) and on 4:2:0 (must fail like `jpeg.Decode`); missing EOI; truncation inside every scan; > 100 scans |
| `TestXScanProgEqual` (PD1) | C-D2 after every scan over the set, the generator, truncations and mutations |
| `TestXPipeEqual` (PD2) | D4 forced (thresholds 0) == serial × budget {exhausted at SOS, exhausted at EOI, 1, 2, 4, 8} × GOMAXPROCS {1, 2, 4, NumCPU}; G7 asserts it ran |
| `TestXPipeMarkers` | mutations between and inside scans, each == serial: garbage bytes, FF fill, `FF 00`, `FF Dn`, `FF FF 00`, `FF FF D3`, extra or duplicate DHT/DQT/DRI, a DHT redefining a table between scans, a DQT after the last scan, APP14 changes, missing EOI, RST with ri == 0, RST after the last scan, 4:2:0 progressive with DRI, 101 scans |
| `TestXPipeFallbackZero`, chaos | zero fallbacks on libjpeg and jpegenc files; chaos knob: random Gosched/sleep per row, random helper denial, forced fallback at a random scan and row, injected worker error and panic; result == serial; `checkNoLeak` |
| IntoNative | dst nil, fresh, dirty (0xA5, bogus Rect/stride/ratio, per-plane cap n−1, n, n+4096), wrong type, another file's result; A→B→A over shuffled corpus permutations incl. progressive odd sizes and missing components; fields unchanged on error; late APP14; overlap with NewDecoderBytes input |
| Into, IntoRGBA | bytes == `draw.Draw(…, draw.Src)` for every file incl. CMYK, YCCK, RGB, gray, 4:1:1, flex; go-webp `dirty()` checks |
| Sequential UseThreads | == serial × thresholds 0 × budgets × GOMAXPROCS × batch {1, 2, 7, 64, max}; marker mutations; helper panics re-raised |
| Context, limits | `countdownCtx` at every poll index (workers included); limit passes, limit+1 fails; a huge header allocates under 1 KB |
| Allocs (not under race) | Reset+Into: 0 on baseline, progressive (serial path), RST files; threads ≤ 4 per helper; warm package functions ≤ 2 |
| jpegenc sequential | C-E0: zero options == `jpeg.Encode(nil)` bytes, 16 types × sizes 1..70; threads == serial at band boundaries ±1, widths 1..64, 2/3/7 bands; Append(prefix) == prefix+Encode; RST and OptimizeHuffman decode DeepEqual to the plain encode; OptimizeHuffman == `jpegtran -optimize` tail on sizes without padding blocks |
| jpegenc progressive | `TestStoreReplay` (C-E1) 16 types × sizes 1..70 × q {1, 10, 50, 75, 90, 100} × every Subsampling × every level; `TestPixelsInBounds` (C-E3); `TestJpegtranGolden` (C-E2, about 500 cases EST) and `TestJpegtranLive`; `TestScriptRules` (C-E4); `TestHuffGen` (C-E6, incl. totals above 1e9 and a single count above 1e9); coder cases from crafted stores (BE > 937, EOBRUN 0x7FFF, ZRL with buffered bits, length limiting); `TestProgThreadsBytes` (C-E5) × fill bands {2, 3, 7} × budgets × GOMAXPROCS; `TestEncodeContextNoWrite`; `TestMaxMemory`; `TestCoefRange` (\|AC\| ≤ 1020 on adversarial blocks at q=100); `TestGenStripFresh` |

**Fuzz** (each ≥ 1 hour on M5, under the lock, before its phase ships): `FuzzDecoder` (serial, UseThreads at thresholds 0, Into with a dirty dst, against `jpeg.Decode`/`draw.Draw`, progressive seeds); `FuzzDecProgGen` (exists) extended to run D3 and D4 against `jpeg.Decode`, which reaches deep paths far better than raw bytes; `FuzzEncoder` (threads vs serial, zero options vs `jpeg.Encode`, Progressive with C-E1/C-E3/C-E5, w, h ≤ 70, every source type, quality, subsampling); `FuzzHuffGen` (C-E6). `make race` runs all threaded tests; `SetLevel` never runs while helpers do.

**Not in CI:** live jpegtran comparisons (goldens cover CI); the cgo libjpeg harness (~/Documents/private/go-jpeg-turbo-libjpeg-cmp needs a clone of go-libjpeg-nrgba, a download); AVX-512 execution.

## 14. Benchmarks

go-webp's method in the existing `benchmarks/` module: `timed()` (suite.go:218; wall, getrusage CPU-ns/op, allocs, B/op), `SatDecode`/`SatEncode` (:292/:310), peak RSS (rss.go), `run.sh` (10 rotated rounds, benchstat). 0C adds jpegdec/jpegenc codecs and progressive inputs: 960×1280 variants committed; 12 MP variants generated at run time from benchmarks/data/photo-4000x3000.rgba by jpegenc Progressive (equal by contract to jpegtran's default script); other scripts (spectral-only, deep SA, per-component DC, DRI on 4:4:4 and gray) from a `gen.sh` that needs jpegtran locally.

**Columns.** Decode: image/jpeg, jpeg, jpegdec serial (D3), +reuse (D1), +bands (D2), +pipeline (D4) at GOMAXPROCS 1, 2, 4, 8, all; Into vs Decode+draw (±threads); wall, CPU-ns/op, allocations, peak RSS, G7 counters. Encode: jpeg.Encode, jpegenc sequential (±threads, 4:4:4), Optimize, Progressive serial and threaded, output sizes. libjpeg-turbo for reference, run manually: tjbench `-yuv -nowrite` (decode), cjpeg/jpegtran process time minus startup (encode).

**Where each number can come from.**

| What | M5 native | Rosetta 2 (GOARCH=amd64) | Needs an amd64 box |
|---|---|---|---|
| Correctness, oracles, fuzz | NEON, purego | go, sse41 (default), avx2 with `ROSETTA_ADVERTISE_AVX=1`; GOAMD64 v1/v3 builds | AVX-512, VNNI, VBMI execution (CI's levels job by chance) |
| Race | arm64 | not relied on (untested) | CI race job |
| G1 machine-code identity | cross-compiled arm64 and amd64 | — | — |
| Timings, G2, calibration | all, with a quiet machine (a background VM used about 67% of one core during the profile runs) | **no**: translated code, AVX2 emulated | SSE4.1/AVX2/AVX-512 timings, pipeline scaling on many-core and multi-CCX x86, the LLC decision |

Never connect to 151.115.91.60 or 192.240.192.130 (released); a new box is the user's call (Q7). Expect ±6% between harnesses (c960_p420 measured 4.42, 4.66 and 4.68 ms in three).

**Expected numbers** ("today" MEAS on M5; everything else EST):

| Workload | Today | Expected | Why |
|---|---|---|---|
| Progressive c960_p420, jpegdec serial | 4.42 ms (jpeg) | 3.8–4.0 ms | D3 −10..−15% |
| Progressive c12_p420, serial / threads | 36.5 ms | 31–33 / 16–20 ms | D3; D4 planning 1.8–2.3x at GOMAXPROCS ≥ 4 |
| Progressive 1920×2560 4:2:0, threads | ≈ 14.2 ms (jpeg) | 6–8 ms | D4 planning; prototype 4.40 ms excluding allocation and record pass |
| Progressive, bands only (no D4) | — | 12 MP: 1.08–1.15x, 1.27x spectral-only (MEAS P6); 960×1280: serial at the default threshold (1.09–1.21x MEAS without it) | final pass 10–16% (25–29% spectral-only) |
| IntoNative progressive (warm) | 4.67 ms, 21 allocs, 9.49 MB | 0 allocs, −1..−5.5% (MEAS P5) | v1's −15..−25% withdrawn |
| IntoNative 420q75 960×1280 (warm) | 1.33 ms, 11 allocs, 1.88 MB | 0 allocs, −1..−2.5% | D1 MEAS P5 −1.3..−2.3% on baseline files; a cold first decode gains more (page faults) |
| 444q92 / 422q92rst allocations | 200 / 49 | 0 with reuse (9 / 9 with error vars alone, MEAS) | error vars + reuse |
| Into NRGBA vs Decode+draw | 7.8 ms | phase 1 ≈ 3.4, phase 2 ≈ 1.5 ms | draw's NRGBA path is generic |
| IntoRGBA vs Decode+draw | 3.4 ms, 6.8 MB | phase 1 ≈ 3.3 ms/0 B, phase 2 ≈ 1.5 ms | SIMD replaces scalar 2.1 ms |
| Threads 420q85 1920×2560 (sequential) | 5.30 ms | 4.0–4.4 ms, +5–15% CPU | 1.47x ceiling |
| Threads gray 1920×2560 (sequential) | 3.94 ms | ≤ 1.15x | 1.26x ceiling |
| Threads 444q92 / 422q92rst | — / 2.32 ms | 5–7x (8 helpers) / 3–5x | 160 / 40 independent intervals |
| Encode RGBA threads (sequential) | 1.49 ms | 2–3x; 3–5x ≥ 5 MP | only the merge is serial |
| Progressive encode RGBA q75 960×1280 | prototype 9.73 ms; jpeg.Encode 1.50 ms; cjpeg about 10.6 ms | serial ≤ 9.73 ms (PE1 gate), threads ≤ about 6.5 ms (PE2 gate ≥ 1.5x); 3–7 ms serial and 1.5–4 ms threaded only if PE3 succeeds (no prototype) | §6.3 |
| Progressive encode size | −3.2% q75, −5.7% q90 vs jpeg.Encode | same (by contract) | — |
| Saturated | — | reuse +10–30%; threads 0..−10% | allocation pressure; helpers rarely free |

## 15. Phased plan

Only phase 0 edits existing code (`jpeg/**` and internal/jpeg's drop-in files); afterwards a track creates files or edits files it owns (tests included). The few existing files outside the drop-in code (README.md, NOTICE, `benchmarks/**`, `_tools/gencorpus`) are edited only by the one track that owns them, and additively: 1B never reruns gencorpus over the committed corpus, whose bytes the DeepEqual oracles depend on. A file passes to a later track only after its owner merged (0C → 1E `benchmarks/`, 1A → 2D `x_padding.go`, 1A → 2C `jpegdec/options.go`, 3A → 3D `x_enc_strip.go`). A track merges when its oracles are green under default, purego and race; Rosetta go/sse41/avx2 is green for any internal/jpeg change; G1–G7 pass for shared code; each touched fuzz target ran an hour; M5 benchstat is attached. Durations are EST.

**Phase 0 (4–6 days)**

| Track | Owns | Content |
|---|---|---|
| 0A (serial) | `jpeg/**`, moved files, `x_ext.go`, `x_knobs.go`, all stubs, `Makefile`, ci.yml, `_tools/gates/` | error vars (own commit, Q3); move with all white-box tests and the tolerance; facade; H1–H8; `layout()`; reset list; G1 (3 targets), G2 (M5), G3 + `make rosetta`, G4, G5, G6/G7 skeletons |
| 0B | `internal/workers/`, `internal/bufpool/` | go-webp v2.1.0 ports, test helpers (LLC deferred) |
| 0C | `benchmarks/` (not `results/`) | jpegdec/jpegenc codecs (stubbed), progressive inputs, `gen.sh` |
| 0D | `_tools/progoracle/`, `testdata/jpegenc/`, test-only jchuff port | golden manifest from jpegtran 3.2.0; literal `jpeg_gen_optimal_table` port; `seqFromStore` helper for C-E1 |

Stub contract fixed by 0A (a stub returns `done=false` or runs the core code). Core files call only the `xHooks` methods, and only through `d.ext` (H1); the methods below hang off `*extState` and are called from those hook methods, so they are linked only where `NewXDecoder` is reachable (G5):
```go
func (x *extState) scanRST(d *decoder, s *xScan) (done bool, err error)    // x_rst.go
func (x *extState) scanPipe(d *decoder, s *xScan) (done bool, err error)   // x_pipe.go
func (x *extState) scanProg(d *decoder, s *xScan) error                    // x_prog_kern.go: stub calls d.decScanProg
func (x *extState) progRecord(d *decoder, s *xScan) (done bool, err error) // x_prog_record.go: stub false
func (x *extState) progRun(d *decoder) (done bool, err error)              // x_prog_pipe.go: stub false
func (x *extState) reconstructBands(d *decoder) error                      // x_bands.go: stub calls d.reconstructProgressiveImage
func (x *extState) parallel(n int, cost time.Duration, item func(i int))   // x_bands.go: stub serial
```
`reconstruct` is the H7 hook method in `x_ext.go`, not a stub: it runs `progRun` and, when that declines, `reconstructBands` (or the core pass when the `noBands` knob is set).

**Phase 1: jpegdec (critical path EST 8–10 weeks: 1A, 1D and PD1 in 3.6–4.3 weeks, then PD2 3–4 weeks plus 1 week of soak, then 1E; 1B and 1C off the critical path)**

| Track | Owns | Content | EST | Kill / ship |
|---|---|---|---|---|
| 1A API | `jpegdec/**`, `x_decoder.go`, `x_output.go`, `x_padding.go` | Options, Reset, H3 GetFeatures, Limits (no MaxScans), ctx, Into variants (Go converters), D1 reuse, package functions incl. *IntoContext, NewDecoderBytes overlap rule, thread-matrix test | 2 weeks | C-D1, C-D3–C-D5 |
| 1B RST | `x_rst.go`, `_tools/gencorpus` | pre-scan, groups, fallback, larger RST files | 1 week | — |
| 1C Pipeline (sequential) | `x_pipe.go` | ring, `handOff`, zeroing experiment | 1–2 weeks | < 10% on M5 → drop |
| 1D Bands | `x_bands.go` | parallel-for, D2 progressive final pass, conversion bands | 3–4 days | — |
| PD1 Serial forks | `x_prog_kern.go`, `x_prog_fork_test.go` | D3a, D3b, D3c (D3a and D3c dropped in phase 1); C-D2; G6 | 1–1.5 weeks | each ≥ 3% geomean or dropped |
| PD2 Scan pipeline (after 1A, 1D, PD1, and Q2; dropped on 2026-12-20, §16) | `x_prog_record.go`, `x_prog_pipe.go` | record pass, workers, chains, parking waits, banded reconstruction, verify/rerun, chaos, G7 | 3–4 weeks + 1 week soak | ≥ 1.3x at GOMAXPROCS 4, CPU ≤ +60%, else drop |
| 1E Calibration (after the others) | `benchmarks/**`, `x_knobs.go` defaults, `README.md` | M5 thresholds incl. progressive; amd64 legs if a box exists | 3–4 days | — |

**Phase 2: packed kernels (2–3 weeks).** 2A colour kernels (`internal/ycc/dec_*`, `dispatch_dec.go`) and 2B fancy kernels (`internal/ycc/fancy_*`) can start after phase 0; 2C fused output, Gray, Fancy (`x_fused.go`, `x_gray.go`, `jpegdec/gray.go`, `jpegdec/options.go`) uses the Refs until kernels land; 2D exact padding (`x_padding.go`).

**Phase 3: jpegenc (may start after phase 0, parallel with phases 1–2)**

| Track | Owns | Content | EST | Kill / ship |
|---|---|---|---|---|
| 3A API, serial | `jpegenc/**`, `x_enc.go`, `x_enc_strip.go`, `x_enc_strip_gen.go`, `_tools/genstrip/`, `x_enc_append.go` | Options, Subsampling, sinks, Append, EncodeContext, ErrOptions | 2–3 weeks | C-E0 |
| 3B threads (sequential) | `x_enc_raw.go`, `x_enc_bands.go` | raw coder, merger | 1–2 weeks | — |
| 3C kernels | `internal/ycc/enc_x_*`, `dispatch_enc_x.go` | phase 3 kernels | 1–2 weeks | — |
| PE1 Progressive, serial (after 3A, 0D) | `x_enc_store.go`, `x_enc_std.go`, `x_enc_huffgen.go`, `x_enc_prog.go`, `x_enc_markers.go`, NOTICE | store, statistics, generator, four coders, markers, dummy blocks, MaxMemory; C-E1–C-E4, C-E6; FuzzEncoder progressive | 3–4 weeks | all oracles green; ≤ 9.73 ms RGBA q75 960×1280 |
| PE2 Progressive threads (after PE1, 0B) | `x_enc_prog_mt.go` | fill bands, per-scan coding; C-E5 | 1 week | ≥ 1.5x at 4 helpers, else serial only |
| 3D 3b (after 3A; uses PE1's generator and store) | `x_enc_opt.go`, `x_enc_meta.go`, `x_enc_rst.go`; takes over `x_enc_strip.go` | sequential OptimizeHuffman (padding blocks kept), metadata, RestartInterval | 1–2 weeks | DeepEqual decode to the plain encode |
| PE3 Tuning (optional, after PE1) | `x_enc_prog*.go`, `internal/dct/prep_*` or `internal/ycc/prep_*` | tuned two-pass or token stream; NEON and SSE4.1/AVX2 prepare kernels | 1–2 weeks | target ≤ 7 ms serial RGBA q75 960×1280; each change ≥ 5% (benchstat) or dropped; kernels ≥ 15% |

**Calendar** (two parallel streams, one developer with agents; EST, summed from the track durations above):
- Week 1: phase 0 (0B, 0C, 0D beside 0A).
- Decoder stream: weeks 2–5 1A, 1D, PD1 (3.6–4.3 weeks); weeks 6–9 PD2 (3–4 weeks); weeks 10–11 PD2 soak (machine time) and 1E (3–4 days).
- Encoder stream: weeks 2–4 3A (2–3 weeks); weeks 5–8 PE1 (3–4 weeks); weeks 9–11 PE2 (1 week) and 3D (1–2 weeks).
- The progressive scope (v0.2.0 plus PD2, PE2, 3D) is about 11 weeks. 1B, 1C, phase 2, 3B, 3C and PE3 add 7–12 developer-weeks with no free stream before week 11: weeks 12–17 on two streams, in later releases, unless they displace a progressive track. All of phases 0–3: EST 15–17 weeks.

Oracles land before their implementations (0D before PE1; G6 and G7 in phase 0).

**Releases and cut lines.** v0.2.0 with `jpegdec`/`jpegenc` marked experimental until v0.3.0. If PD2 is late or Q2 is not cleared, ship v0.2.0 with 1A, 1D, PD1 and PE1 (EST end of week 8 to week 9), and PD2 in a v0.2.x point release; dropping PD2 changes no API.

**Phase 4 (on demand).** v1's list (DCT scaling 1/2, 1/4, 1/8; Crop with a real `image.Rectangle`; ReadHeader and AutoOrient; DecodeToBuffer with stride; BGRA/RGB; RST-parallel progressive), plus: int16 coefficients with exact widening and a dense DC plane (jpegdec); `Scans []Scan` with `DefaultScans(n)` (nil means default; complete scripts required, every coefficient reaching Al = 0; Ah/Al ≤ 10 as libjpeg's `validate_script`; oracles `jpegtran -scans` and `FuzzScanScript`); progressive RestartInterval for 1x1 sampling only (gray, 4:4:4: one DRI before the first SOS; at every RST emit the pending EOBRUN and BE, pad, reset DC, EOBRUN and BE; oracle `jpegtran -restart NB -progressive`, 120/120 research runs byte-identical); splitting single encoder scans into bands; mozjpeg-style scan search (EST 1–3% smaller, no oracle); `readAll` early-invalid stop; conversion trailing D4's reconstruction bands; the LLC gate.

## 16. Open questions

1. **Order and scope after phase 0.** v2 puts the progressive tracks on the critical path (1A+1D+PD1 ∥ 3A, then PD2 ∥ PE1, about 11 weeks EST) and moves 1B/1C, phase 2, 3B/3C and PE3 after them (weeks 12–17 EST), instead of v1's "phase 1, then 2 or 3". *Recommended:* yes; ship v0.2.0 (experimental) when 1A, 1D, PD1 and PE1 are green (EST weeks 8–9).
2. **Scan pipeline (PD2) and the patent note** (US9936213B2, US10313695B2; the research's reading is not a legal opinion). *Recommended:* build D1–D3 and the encoder unconditionally; start PD2 only after you, or counsel, have read the claims; keep it in its own files with its own knob so it can be dropped without an API change.
3. **Error variables in `jpeg`.** The commit changes no output or error but lowers `jpeg`'s allocations (444q92 200 → 9, 422q92rst 49 → 9, progressive 21 → 15). Does that conflict with "jpeg's speed must not change" (2026-12-10)? *Recommended:* keep it as its own commit or PR; without it jpegdec cannot reach zero allocations unless it forks `decScanSeq` and the RST paths too.
4. **Progressive encoder API:** `Progressive bool` with libjpeg's default script only, or an exported `Scans []Scan` now? *Recommended:* the bool only in v2 (the one script with a byte oracle); `Scans`/`DefaultScans` in phase 4 if asked, with arbitrary scripts test-only meanwhile.
5. **Progressive with RestartInterval.** *Recommended:* NewEncoder rejects it in v2 (image/jpeg and `jpeg.Decode` fail on DRI in non-interleaved scans of components sampled above 1x1, i.e. luma in 4:2:0, 4:2:2 and 4:4:0); allow gray and 4:4:4 in phase 4 with the `jpegtran -restart NB -progressive` oracle. Rejecting it permanently is the simpler alternative.
6. **Phase 0 now, or after CI's floor is go1.27.6?** *Recommended:* now, moving the scanfix tolerance with the white-box tests; deleting it and `decKeepEOBRun` later is one small, G1-rebaselined commit.
7. **Merge bar without amd64 hardware.** *Recommended:* M5 timings + Rosetta correctness at go/sse41/avx2 + G1's cross-compiled amd64 identity + CI's levels job; no new AVX-512 code until a machine can run it; README marks amd64 numbers as pending. Rent a short-lived AVX-512 box (Zen 4 or Sapphire Rapids, never the released IPs) for about 2 days at 1E before publishing amd64 claims.
8. **go-webp divergences.** Keep a stateful `Decoder` with `Reset` (go-webp's is immutable and validates headers in `NewDecoder`), `UseThreads` as the encoder's option name (go-webp's encoder uses `ThreadLevel`), and an encoder that reads src in place (go-webp snapshots it)? *Recommended:* keep all three and document them: reuse is the measured win, one name for one meaning across both packages, and a snapshot would cost a copy of every source.
9. **G2 and code placement** (raised in the phase 0 review, after the decisions below). Phase 0 misses G2 on benchmarks whose hot code G1 found byte-identical (§11 G2), and a commit that only moves the source swung one benchmark by 9.88%: at 1%, G2 measures where the linker puts the decoder as much as what it runs. *Recommended:* accept phase 0 with G2 waived for alignment, and give G2 a layout-noise control from now on: build the base two or three more times with only the placement of the codec's text changed (a reachable padding function of 16, 32 and 48 bytes linked ahead of it), and count a regression only where it exceeds both 1% and the spread between those base builds. The alternative is to keep G2 strict and treat every such miss as a regression to explain, which Go source cannot fix (no per-function alignment control).

### Decisions (2026-12-16)

The user accepted the recommendations of Q1–Q8 (Q1–Q6 and Q8 as written), with one change to Q7, and on 2026-12-17 the recommendation of Q9:
- **Q7:** development and merges run on M5 plus Rosetta 2 (go, sse41, avx2) and CI until the code is stable and working; at the end the user provides an amd64 machine with AVX-512 and AMX for one day for the amd64 timings, AVX-512 execution and the final calibration. No other amd64 hardware is used in between.
- **Q2:** D1–D3 and the encoder go ahead; PD2 starts only after the user has read the patent claims and cleared it.
- **PD2 dropped (2026-12-20).** After reading the claims of US9936213B2 and US10313695B2 (both in force until 2033), the user decided not to build the scan pipeline at all. `jpegdec` decodes the scans of a file in order on one goroutine; the README says so. §8.4 and the PD2 rows of §15 stay as the record of the research; the stubs `x_prog_record.go` and `x_prog_pipe.go` always decline.
- **Q9:** phase 0 is accepted with G2 waived for code placement, and every later performance claim uses the layout-noise control.
- **Release:** phase 1 and PE1 ship in one pull request.
- **Fuzzing for that pull request (2026-12-20):** each fuzz target that phase 1 or PE1 touched runs 30 minutes, not an hour: FuzzXProgGen, FuzzXBands, FuzzEncoder, FuzzStoreReplay, FuzzHuffGen and FuzzProgScript in internal/jpeg, FuzzDecoder in jpegdec and FuzzEncoder in jpegenc.

### Phase 1 deviations (review of 2026-12-17)

Phase 1 (1A, 1D, PD1 and 3A, integrated on `feature/extended-api` from d19f5c4) differs from the sections above as follows. The sections keep the plan; this list is what was built, and why.

- **D3a and D3c dropped (§8.2, §8.3).** Neither met the kill criterion of 3% geomean on M5 over the progressive bench set. D3c (deferred corrections, one shift per symbol) gained +0.61% on top of D3a and D3b, within a 5.04% spread of code placements, and made two of the three 150×103 inputs 14% and 16% slower. The integration kept D3a at 3.18% on top of D3b, against the 3% bar with a 0.81% spread; measured again over the nine files of the set (`benchmarks/data/prog` and the 12-megapixel files of `benchmarks/gen.sh`), 10 rotated rounds at four code placements on an M5 Pro, it gained 2.64–2.82% in one run and 2.22–2.92% in a second, below the bar at every placement, so it was dropped too, and `decBlockACRefine` is called unchanged. The user confirmed the drop on 2026-12-17. What remains of PD1 is D3b: `Decode` of a `Decoder` takes 8.53–8.87% less time than with `decScanProg` and 11.10–11.99% less than `jpeg.Decode` over those nine files, and no file of twenty is slower than with `jpeg.Decode` (the closest is 5.6% faster).
- **Conversion bands (§5.3, §9).** They run for `DecodeInto` and `DecodeIntoRGBA` only; `DecodeIntoNative`'s RGB and CMYK conversions stay serial. Besides "≥ 64 rows per band" they need at least two bands and an estimated cost (`xPackPixelCost`) of at least `xMinWork` (1 ms).
- **Packages (§3).** `internal/encref` (3A) is the reference encoder of the chroma subsamplings (C-E0) that the tests of `internal/jpeg` and `jpegenc` compare with. `internal/ctxio` (go-webp's, before phase 1) reads the input under a context. `internal/leveltest` applies `JPEG_TURBO_LEVEL` to the tests of `jpegdec` and `jpegenc` (`make rosetta`); the facade's tests in `jpeg/` stay at the default level, as drop-in code.
- **API (§4).** `XContext` is declared once, in `x_decoder.go`, and serves the decoder and the encoder. `jpegdec` exports `ErrOptions` and `ColorSpace.String` beyond §4.1. A nil `context.Context` panics with "jpegdec: nil Context" or "jpegenc: nil Context" at the call, before the options and `ErrReleased` checks (§9's "before anything else"; §9's "after the checks of the options" is about an already-done ctx). A warm `Decoder` allocates nothing for an input of the same layout (size, colour space, sampling, baseline or progressive) as an earlier one, not for any input. `Reset` drops the previous input before it reads the next, so a panicking reader leaves the `Decoder` with an empty input. Both packages are experimental until v0.3.0, as §15 says.
- **Threads.** One `useThreads` field, set by `SetUseThreads`, gates every parallel stage. The allocations that `UseThreads` adds are a fixed part per parallel stage and 3 to 4 per helper (3 with no helper, 9 with one, 15 with three, 26–27 with six, M5 Pro), so §13's "≤ 4 per helper" holds only from about seven helpers up; `TestAllocsThreads` allows 4 per helper plus 8 per call.
- **Limits.** A frame that an APP14 segment after the first SOS marker makes RGB is checked against `MaxMemory`, with its `*image.RGBA`, when the decode delivers it: `xMemory` runs at that marker, before the segment.
- **Test hooks.** `XCounts`, `XDecoder.CountsForTest` and `XZeroThresholdsForTest` are exported from `internal/jpeg` for the tests of `jpegdec`, which call the last directly and the others through `jpegdec/export_test.go` (`CountsForTest`); package `jpeg` does not reach them (G5).
- **Gates (§11).** G5 also compares every symbol of the module in the drop-in program with the base's and allows only `(*decoder).layout`; G6 runs the four sentinels of the copies of the core. `TestXScanProgEqual` compares a quarter of its truncations under the race detector.
- **Drop-in encoder, documented.** When the writer and the image would both panic, `image/jpeg` panics with the writer's value and `Encode` (and `jpegenc`) may panic with the image's, because the drop-in encoder buffers more output before its first `Write` (README, "What differs"). Phase 1 does not change the drop-in code.
- **Owed before phase 1 shipped, done on 2026-12-20.** Each fuzz target that phase 1 or PE1 touched ran 30 minutes on M5 under the lock, with no failures (the Decisions of §16; `FuzzDecoder` covers `UseThreads` at zero thresholds). CI was re-timed on GitHub (run 50590814181, pull request #6): the test legs take up to 19 minutes, race 23 and the levels job 31 (four levels on AVX-512), so their timeouts went from 40 minutes to 60, 70 and 95, and race's `go test -timeout` from 30 to 40 minutes, about three times each as before.

### PE1 deviations

PE1 (on `feature/extended-api`, from b22e0d5) differs from the sections above as follows. The sections keep the plan; this list is what was built, and why; each track adds what it built differently.

- **Store front end (§6.3).** No `x_enc_std.go`: `_tools/genstrip` already copies `encScanStd` and `encStdCode` with the sink (`xEncScanStd`, `xEncStdCode`). It now writes a second copy of every copied method, `xStoreM` (`xStoreScan`, `xStoreColor`, `xStoreGray`, `xStoreScanStd`, `xStoreStdCode`), with the sink `*xStoreSink` and `e.encQuant(src, stride, comp)` rewritten to `s.quant(e, src, stride, comp)`, the same `dct.FDCTQuant` with the block's place in the store as its output; and a store copy of the functions of 3A's `x_enc_strip.go` that take a sink (`xStoreStrips` from `xEncStrips`), so `x_enc_strip.go` is a genstrip source too. genstrip refuses a function of `x_enc_strip.go` that codes blocks itself, calls a copied method or uses a sink function other than by a call (`TestGenStripStore`). Only `xStoreScanStd`, which runs for rectangles within 15 of the int limits, quantizes into the batch (`encStdQuant` is not a copied method) and copies to the store. The direct writes were chosen over a copy by measurement (`BenchmarkStoreFill`, q75, 960×1280, M5 Pro, 10 rotated rounds, at four code placements: the base build and three with a padding function of 16, 32 and 48 bytes before the codec): the fill takes 915–918 µs for RGBA, 666–670 µs for 4:2:0 YCbCr and 445–449 µs for gray, against 912–920, 662–668 and 438–439 µs for the same pipeline with the blocks dropped (the conversion and FDCT of §6.3's MEAS: for RGBA and YCbCr no difference in seven of the eight comparisons and 0.8% in the eighth, for gray 1.4–2.2%), while a sink that copies each block from the batch to the store takes 7.5–8.7%, 10.5–11.4% and 8.7–9.7% longer than the fill. A hand-written fill that computes each block's place from its loop variables, the lower bound, is up to 1.4% faster than the fill for RGBA and YCbCr and 2.4–3.3% for gray, where the bookkeeping of the places is paid on every block; `jpeg.Encode` takes 1.47–1.48 ms, 1.20–1.21 ms and 0.91–0.93 ms.
- **Allocation (§6.3, §9).** `internal/jpeg` must not import `internal/bufpool`, whose initialisation would then run in every program that uses package `jpeg` (G5), so the store takes its buffers from an `XStoreAlloc` (nil: `make`). `jpegenc`'s `storeAlloc` takes them from two `bufpool.Pool`s (`[64]int16` blocks and `uint64` bitmaps), which share the process-wide budget with `jpegdec`'s pooled `Decoder`s.
- **MaxMemory (§9).** The store's size is checked before anything is allocated or read (`xStoreLimit`, before `XAppendProgressive` takes its pooled state): a store larger than MaxMemory is an `*XEncMemoryError` (size and limit) for `jpegenc` to map to `ErrMemoryLimit`, a typed error rather than a sentinel for the reason of `XLimitError` (an `errors.New` variable is initialisation code in every program that imports package `jpeg`). A size equal to the limit passes. On 32-bit platforms a store above the largest int (4:4:4 from about 18350×18350 pixels) cannot be allocated and fails with jpeg.Encode's "image is too large to encode", but only after the comparison with MaxMemory, so that a limit below the size gives `ErrMemoryLimit` on every platform; `NewEncoder` does not check it. (The integrated version compared the int limit first, and jpegenc's `TestMaxMemory` failed on linux/386, CI's ports job; `TestStoreGeometry` now checks the order at 18360×18360 and 65535×65535 4:4:4 on both word sizes.)
- **Rectangles near the int limits.** Where jpeg.Encode runs image/jpeg's coordinate loops and those pass the end of the store's grid (they wrap around and do not end in practice, or end in a panic of the image), the fill reads what the sequential encode reads, with its panics, up to the first block past the grid, and then fails with jpeg.Encode's error "image is too large to encode". Where `Dx` or `Dy` overflows, the store has no size: the encode fails with that error before reading a pixel. A progressive file cannot be written there in either case.
- **Table generator (§6.3, §10.3).** `xHuffTable.gen` (`x_enc_huffgen.go`) makes libjpeg-turbo 3.2.0's merges with two queues (the leaves sorted once, the merged trees in the order they are made, which is their order by count, then larger index) instead of a sparse version of the C search; it fills the codes in `huffmanLUT`'s layout as it goes, and `encEntries` writes them in `encHuff`'s, so no `encHuffOf` is added and `encode_huff.go` does not change. The halve-and-rerun rule halves at once, without a merge, while a single count exceeds 1e9, since no merge can take that tree; the tables are the rule's. Two cases where libjpeg makes no valid table get one from gen without halving: codes longer than `MAX_CLEN` (33 to 44 bits, from counts that grow like the Fibonacci numbers, totals from about 1.5e7, where jpegtran stops with `JERR_HUFF_CLEN_OVERFLOW`) are shortened by Annex K.2 like codes of 17 to 32 bits, and 255 or 256 symbols, where the C code's uint8 length counters wrap, are counted in int32 (no JPEG alphabet has more than 176). Negative counts are taken as 0. The benchmark's histograms are those of the 10 tables of a progressive RGBA q75 encode of `testdata/photo-960x1280.jpg` (jpegtran 3.2.0 on `Encode`'s output, counted by `internal/ljref`), embedded in the test and checked by a live jpegtran test. On them `gen` takes 4.06–4.09 µs per image for the 10 tables and their codes, `internal/ljref`'s port 8.63–9.00 µs and the prototype's generator 102.7–113.8 µs, §6.3's 0.12 ms (`BenchmarkHuffGen`, medians of 10 rotated rounds at four code placements, M5 Pro).
- **Coders and markers (§6.3).** `x_enc_prog.go` and `x_enc_markers.go` hold the encoder that `jpegenc` will call: `XAppendProgressive(ctx, dst, m, o, p)` and `XEncodeProgressive(ctx, w, buf, m, o, p)`, with `XProgOptions{MaxMemory, Store}` for what `XEncOptions` lacks. They are new names in new files because `x_enc.go` is 3A's. Built differently from the plan:
  - *One buffer.* The header, each scan's DHT and SOS segments and entropy-coded data, and EOI go into one growing buffer (dst's spare room on the append path, buf on the writer path), which `XEncodeProgressive` hands to w in one Write, followed by Flush when w has `bufio.Writer`'s Flush and WriteByte, as `jpeg.Encode` flushes. Buffers per scan would need a copy into one for the single Write; the emit pass writes into the buffer it is given (`startEmit`), so PE2 can still give each scan its own.
  - *Reserve.* The emit passes keep 542 B free before each block (each MCU in a DC scan), not the estimated 520 B: 64 pending bits, an EOB run's code and 14 run bits with 937 buffered correction bits, and 63 coefficients of up to 17 bits, doubled for byte stuffing, plus 16 B for the word store (the comment on `xProgReserve` has the cases).
  - *No statistics pass in DC refinement scans.* They have no table, so their counts would go unused; libjpeg-turbo's jcmaster.c skips that pass too.
  - *Polls.* The context is checked at the start of each scan and every 64 rows of blocks (of MCUs in the interleaved DC scans) in each of the two passes; `TestProgContext` counts the checks.
  - *Correction bits.* An AC refinement scan buffers them as 1024 bits in 16 words and writes them out a word at a time; libjpeg buffers 1000 bits, one per char. The flush rule is libjpeg's (BE > 937, EOBRUN 0x7FFF), which the crafted stores of `TestProgCrafted` reach on both sides.
  - *Script type and script encoder.* The script is a `[]xProgScan`, since `xScan` is the decoder's type. The test-only script encoder is `xProgCode` with any script (`x_enc_prog_script_test.go`): random valid scripts with Al up to 13 go through both decoders, a white-box decode and `internal/ljref`, and with Al up to 10 are compared with `jpegtran -copy none -scans` (live).
  - *C-E3's djpeg* is not run: the live tests compare the files with jpegtran's byte for byte instead (1700 cases for the encoder's script, 600 random scripts).
  - *Speed.* RGBA q75 960×1280 (`BenchmarkProgEncode`, M5 Pro, medians of 10 rotated rounds at four code placements): the encode takes 7.80–7.89 ms, under PE1's gate of 9.73 ms, and `jpeg.Encode` 1.47–1.49 ms in the same runs (5.3x). By stage: the fill 0.92 ms, the statistics passes 2.83–2.92 ms, the tables with their DHT segments 5.1–5.3 µs and the emit passes 3.64–3.71 ms (the prototype's 0.91, 3.64, 0.12 and 5.06 ms). Gray: 6.83–6.94 ms against 0.93–0.94 ms.
- **jpegenc wiring (§4.2, §6.3).** `Options.Progressive` and `Options.MaxMemory` carry §4.2's comments, changed where they would not be true of this version: no "OptimizeHuffman is implied" and no "(and of OptimizeHuffman)" (that field is 3D's, not here); MaxMemory gives the store's size per block and MCU, and says that it is checked before the image is read; UseThreads says that every encode, progressive or not, runs on the calling goroutine (PE2 has not started). §6.3's NewEncoder error "Progressive with RestartInterval" does not exist (no RestartInterval field); MaxMemory < 0 is `ErrOptions` with or without Progressive, as jpegdec rejects a negative `Limits.MaxMemory`. Built differently from §4.2:
  - *ErrMemoryLimit is wrapped,* not returned bare: the error is `fmt.Errorf("%w (%d > %d)", ErrMemoryLimit, size, max)`, so that `errors.Is` matches it and the message gives the store's size and the limit (`jpegenc: coefficient store exceeds MaxMemory (104448 > 102400)` in the example), as jpegdec's `*LimitError` matches `ErrLimit`. The error is all that such an encode allocates: 5 allocations, 147 B, the codec's `*XEncMemoryError` included (measured; `TestMaxMemory` bounds 10 failing encodes of a 60000×60000 image to 10 KiB, and its `At` panics if called).
  - *Append copies.* `Append` builds the file in a pooled buffer and appends it to dst once complete, instead of building it in dst's spare capacity as `XAppendProgressive` can: the emit passes keep 542 B free (the reserve above), so building in place would grow a dst that the file fits in, against "Append allocates only if cap(dst) is short". The copy also leaves dst's spare capacity unwritten on error, which the documentation now says (sequential Append may overwrite it).
  - *File buffers.* The writer path and Append take the buffer from a `bufpool.List[[]byte]` (the most recently returned buffer, whatever its size, under the budget shared with the stores and jpegdec); a warm Encoder with Progressive allocates nothing per encode in every layout (`TestProgressiveAllocs`), the bound measured.
  - *Polls.* `EncodeContext` documents the checks it makes with Progressive (each fill strip, the start of each scan, every 64 rows of blocks or MCUs of each pass), and `TestEncodeContextNoWrite` cancels at every one of them: no Write, Append returns dst.
  - *Empty images* are written as without Progressive, still in one Write from the pooled buffer.
- **Speed through jpegenc (§6.3, §14).** `BenchmarkProgressive` (`jpegenc`, a warm `Encoder` with Progressive writing to `io.Discard`, against `jpeg.Encode` of the same image; M5 Pro, medians of 10 rotated rounds at four code placements, the base build and three with a padding function of 16, 32 and 48 bytes before the codec): RGBA q75 960×1280 7.52–7.75 ms against 1.45–1.48 ms (5.1–5.3x), under PE1's gate of 9.73 ms, so the coders were not changed; RGBA q90 11.47–11.78 ms against 1.85 ms (6.2–6.4x); the decoded 4:2:0 file of the photo (`*image.YCbCr`) q75 7.36–7.43 ms against 1.19–1.23 ms (6.0–6.2x); gray q75 6.70–6.73 ms against 0.91–0.92 ms (7.3–7.4x); the benchmarks module's 12 MP RGBA photo q75 62.9–63.5 ms against 14.3–14.4 ms (4.4x). A warm encode allocates nothing at any of these sizes. Append's copy of the finished file (176 KB at RGBA q75) is not measured separately.
- **Goldens (C-E2, §13).** The manifest has 717 cases, not about 500: the 484 of `SubsamplingAuto` (jpeg.Encode's gray and 4:2:0) and 233 of the other subsamplings, which the first PE1 manifest lacked, so CI compared 4:4:4, 4:2:2 and 4:4:0 files with jpegtran only through the live tests, which it does not run (with the dummy DC of 4:2:2 and 4:4:0 set to 0, every CI-mode suite passed; with the new cases `TestJpegtranGolden` fails 89 of them). `internal/encoracle`'s tokens `444`, `422`, `440`, `gray` (from colour sources) and `420` (from gray) cover every small size, luma block counts odd across, down and both, the medium sizes with every pattern, sub-images, the 960×1280 photo in every layout and three 2048×1032 images that reach EOBRUN 0x7FFF in 4:2:2, 4:4:0 and 4:4:4 (chroma included). `_tools/progoracle` writes jpegenc's sequential file for them after checking it against `internal/encref`, as it checks jpeg.Encode's against image/jpeg's, so the manifest still does not depend on the encoder under test.
- **jpegenc's documentation of the exceptions.** `Options.Progressive` promises jpegtran's bytes "wherever jpegtran writes a file" and names the two places where it does not (sides above 65500 pixels, `JPEG_MAX_DIMENSION`; histograms that stop libjpeg's table generator); the package comment's "the errors and the panics are those of jpeg.Encode" is about encodes without Progressive, and Progressive lists its three differences (MaxMemory; the 32-bit int limit above; "Rectangles near the int limits", checked through the API by `TestProgressiveIntLimits`). The package comment and the README's License section say that every program importing `jpegenc` links the IJG-licensed files, whether or not it sets Progressive, and what condition (2) asks of a binary-only distribution (§6.3 "Licensing" planned the notices for NOTICE only).
- **Fuzzing (§13).** internal/jpeg's `FuzzEncoder` keeps its signature, which `FuzzStoreReplay` shares, and draws the progressive part from its inputs: every input that does not panic also runs C-E1 (`xStoreCheck`, garbage in the store when `pix[0]` is odd) and `XAppendProgressive` with a MaxMemory that `len(pix)%4` selects (none, the store's size, one byte less, 1), checked by the prefix rule, C-E3's decodes and coefficients, and, when `pix[0]&2`, `XEncodeProgressive`'s single Write. jpegenc's `FuzzEncoder` gains a `prog` argument (Progressive, and a MaxMemory of none, the size, one byte less or a negative one), so its cached corpus of the old signature is ignored; there is no committed corpus for either target.

## Sources

Research of 2026-12-16 (code and result files copied to `~/Documents/private/go-jpeg-turbo-debug/extended-api-v2-research/`, outside the repo; images and libjpeg-turbo sources not kept): `specdrift/` (drift, sizes, allocations, Rosetta logs), `progprof/results/` (timings, stage split, P2–P6 prototypes, sample(1)), `progdec-research/` (`decode_progressive.selA.go`, `decode_scan.B.go`, `selA2.txt`, `selAB.txt`, `pipe2.txt`–`pipe5.txt`, prototype `repo2/jpeg/x_pipe.go`), `encmap/` (encoder map, prototype `repo/jpeg/xprog_test.go`, `run4.txt`), `progenc-research/` (libjpeg-turbo 3.2.0 sources, the 765-line port `tools/jfile/ljenc.go`, `rst_results.txt`), `specv2-progfirst/binsize/` (G5 baselines), `design-correctness/` (empty-image and DRI checks), `fc-encdec-4XiSqP/linktest` and `specv2-fix/lt2` (hook linking, §3), `fc-encdec-4XiSqP/genopt` (generator sentinels, §6.3). Tracks that build on a prototype copy it into the tree first. go-webp: `/Users/amangeldy/Documents/work/other/go-webp` at v2.1.0 (d5ea480).
