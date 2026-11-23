# Extended API: `jpegdec` and `jpegenc`

Both judges ranked the go-webp-shaped design first; this spec builds on it, adds their grafts and fixes their errors: hooks reached only via function values (§5.2), mandatory error variables (§5.1), draw fast paths and YCCK/flex types (§4.2), never-scanned padding and reading to EOF (§4.1, §3.1), `Features.ColorSpace`, the progressive, Amdahl and batch estimates (§4.3–4.4, §8), VNNI gating (§6). New here: preassigned progressive buffers would turn never-scanned components mid-gray (scan.go:381), so H5 hands them out lazily. Line numbers refer to `jpeg/*.go` at 8ebae17 (`internal/jpeg/` after phase 0).

## 1. Goals and non-goals

**Goals.** Opt-in `jpegdec` and `jpegenc` shaped like go-webp v2 (NewDecoder/Options/DecodeInto/…Context, NewEncoder/Encode/EncodeContext/Release, UseThreads, one process-wide helper budget). Zero options reproduce the drop-in: `Decode` is DeepEqual to `jpeg.Decode` (errors too), `jpegenc.Encode` writes `jpeg.Encode(w, m, nil)`'s bytes. Phase 1 is UseThreads and DecodeInto with reusable buffers, plus cheap extras (Reset, GetFeatures, Limits, context). Every feature has an oracle; benchmarks report wall, CPU and allocations on M5 Pro and EPYC 8124P. `jpeg` keeps its output and speed (§5.4).

**Non-goals.** Behaviour changes, pools or helpers in `jpeg/`; entropy-parallel progressive decoding (eobRun and tables span scans); speculative Huffman; int16 rings; serial coefficient batching (2–8% slower on Zen 4, decode_bench_test.go:34-47); restart markers added by UseThreads; default limits; lenient modes; arithmetic, 12-bit, lossless, progressive encode; djpeg-identical output.

## 2. Package layout

```
jpeg/              facade: aliases, Decode/DecodeConfig/Encode wrappers, RegisterFormat
internal/jpeg/     package jpeg: today's codec (git mv), hooks, x_*.go opt-in code
internal/workers/  internal/bufpool/  go-webp v2 ports
internal/cpuinfo/  + llc.go (go-webp sharedLLC)
internal/ycc/      + decode and encode kernels
jpegdec/ jpegenc/  opt-in API;   benchmarks/  separate module (go-webp suite)
```
`internal/jpeg` keeps the package name `jpeg` and `jpeg.FormatError = core.FormatError` is an alias, so `%T`, messages and `errors.As` are unchanged; only `PkgPath` changes (Q2). Opt-in code lives in `x_*.go` files with `x`/`X`/`ext`-prefixed identifiers (the link gate greps them). Neither package registers with `image`. `jpegdec`/`jpegenc` avoid clashing with go-webp's `decoder`/`encoder` while keeping its method sets (Q1).

## 3. Public API

### 3.1 jpegdec

```go
// Package jpegdec decodes like jpeg.Decode; nil or zero Options are exactly jpeg.Decode.
package jpegdec

type Options struct {
	// UseThreads borrows helpers from the process-wide budget (GOMAXPROCS-1,
	// shared with jpegenc); it never waits or changes results.
	UseThreads bool
	// Upsampling applies to DecodeInto and DecodeIntoRGBA only (Fancy: phase 2).
	Upsampling Upsampling
	// Limits are checked before the allocation they guard; zero means none.
	Limits Limits
}

type Upsampling uint8

const (
	Nearest Upsampling = iota // == draw.Draw(dst, b, Decode's image, b.Min, draw.Src)
	Fancy                     // libjpeg-turbo triangle filter (4:2:2, 4:2:0, 4:4:0)
)

// Recommended for untrusted input: {MaxPixels: 1 << 28, MaxScans: 100, MaxMemory: 2 << 30}.
type Limits struct {
	MaxPixels int64 // SOF width*height
	MaxScans  int   // SOS count
	MaxMemory int64 // padded planes + 264 B/block if progressive + output, at the first SOS
}

var ErrLimit = errors.New("jpegdec: limit exceeded") // errors.Is matches every *LimitError

type LimitError struct {
	Limit      string // "MaxPixels", "MaxScans", "MaxMemory"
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

// Features is the frame as known at the first SOS; a later APP0/APP14 can change
// ColorSpace and Decode's type, as with jpeg.DecodeConfig.
type Features struct {
	Width, Height, Components int
	Factors                   [4][2]uint8 // declared H, V per component
	Flex                      bool        // non-standard sampling: Decode returns 4:4:4
	ColorSpace                ColorSpace
	Progressive               bool
	RestartInterval           int
}

// Ratio is Decode's YCbCr ratio; ok only for ColorYCbCr without Flex.
func (f Features) Ratio() (r image.YCbCrSubsampleRatio, ok bool)

// Decoder keeps its memory between calls (steady state allocates nothing).
// Not safe for concurrent use.
type Decoder struct{ /* unexported */ }

// NewDecoder reads r to EOF (jpeg.Decode stops ≤4 KB past EOI), so it consumes
// trailing bytes and fails if r does; it returns only read errors.
func NewDecoder(r io.Reader, options *Options) (*Decoder, error)
func NewDecoderBytes(data []byte, options *Options) *Decoder // aliases data
func (d *Decoder) Reset(r io.Reader) error                   // keeps options and memory
func (d *Decoder) ResetBytes(data []byte)
// GetFeatures parses up to the first SOS with the full decoder (Decode's errors).
func (d *Decoder) GetFeatures() (Features, error)

// Decode returns what jpeg.Decode(bytes.NewReader(input)) returns.
func (d *Decoder) Decode() (image.Image, error)
func (d *Decoder) DecodeContext(ctx context.Context) (image.Image, error)
// DecodeIntoNative is Decode reusing dst's memory (§4.1).
func (d *Decoder) DecodeIntoNative(dst image.Image) (image.Image, error)
func (d *Decoder) DecodeIntoNativeContext(ctx context.Context, dst image.Image) (image.Image, error)
// DecodeInto writes packed NRGBA (A = 255) under go-webp's contract (§4.1).
func (d *Decoder) DecodeInto(dst *image.NRGBA) (*image.NRGBA, error)
func (d *Decoder) DecodeIntoContext(ctx context.Context, dst *image.NRGBA) (*image.NRGBA, error)
// DecodeIntoRGBA writes DecodeInto's bytes.
func (d *Decoder) DecodeIntoRGBA(dst *image.RGBA) (*image.RGBA, error)
func (d *Decoder) DecodeIntoRGBAContext(ctx context.Context, dst *image.RGBA) (*image.RGBA, error)
// Phase 2: the Y plane when Decode returns Gray or YCbCr (chroma entropy-decoded,
// not reconstructed); otherwise draw.Draw's bytes into *image.Gray.
func (d *Decoder) DecodeIntoGray(dst *image.Gray) (*image.Gray, error)
func (d *Decoder) DecodeIntoGrayContext(ctx context.Context, dst *image.Gray) (*image.Gray, error)

// Package functions read r to EOF and borrow a pooled Decoder; concurrency-safe.
func Decode(r io.Reader, options *Options) (image.Image, error)
func DecodeContext(ctx context.Context, r io.Reader, options *Options) (image.Image, error)
func DecodeInto(r io.Reader, dst *image.NRGBA, options *Options) (*image.NRGBA, error)
func DecodeIntoNative(r io.Reader, dst image.Image, options *Options) (image.Image, error)
```

### 3.2 jpegenc

```go
// Package jpegenc encodes like jpeg.Encode; nil or zero Options write its bytes.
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
	UseThreads  bool // band-parallel, identical bytes; At-read images stay serial
	// Phase 3b, added with the features:
	RestartInterval int    // MCUs per interval
	OptimizeHuffman bool   // same decoded pixels
	ICC, EXIF, XMP  []byte // APP2 (chunked), APP1, APP1
	Comment         string
}

var ErrReleased = errors.New("jpegenc: Encode called after Release")

// Encoder reads src in place; safe for concurrent use (scratch is per call).
type Encoder struct{ /* unexported */ }

func NewEncoder(src image.Image, options *Options) (*Encoder, error) // validates options, bounds
// Encode: the number and sizes of Writes are unspecified; on error w may hold a prefix.
func (e *Encoder) Encode(w io.Writer) error
func (e *Encoder) EncodeContext(ctx context.Context, w io.Writer) error
// Append allocates only if cap(dst) is short; on error it returns dst.
func (e *Encoder) Append(dst []byte) ([]byte, error)
func (e *Encoder) AppendContext(ctx context.Context, dst []byte) ([]byte, error)
// Release waits for running calls and drops src; later calls return ErrReleased.
// Idempotent, nil-safe, optional.
func (e *Encoder) Release()
func Encode(w io.Writer, src image.Image, options *Options) error
```

## 4. Semantics

### 4.1 Input, reuse and the DecodeInto contracts

**Input and reset.** The core reads through `xSliceReader` behind `fill()` (reader.go:178): one 4 KB memcpy per refill, about 1%. `readAll` is go-webp's (size hint from `Len`/`Stat`, 64 KiB, ×4 growth). Each call runs `x.d = decoder{}` (15 KB, under 1 µs), zeroing all state the drop-in assumes zero (nComp, maxH/V, quant, eobRun, bits, bytes, huff.nCodes, flex), so a missing table still fails. It then reattaches the retained 4 KB decLUTs (`decLUTValid=false`), coefficients and scratch. Holding the core by value saves Decode's 16 KB allocation.

**Lazy buffers (H5).** `progCoeffs[ci]` is handed out cleared where Decode allocates it (scan.go:165), with a cleared `decNZ[ci]` and `decNZValid[ci]=true`. That matches decode_scan.go:285, because nothing reads the mask before the first AC scan, and leaves `decScanProg` untouched.

**DecodeIntoNative(dst).** The output type is predicted at the first SOS: Gray (1 component), YCbCr (3, not `isRGB()`), RGBA (3, `isRGB()`), CMYK (4). If dst has that type, each plane whose capacity reaches Decode's MCU-padded length is resliced to it; only short planes are replaced. Lengths: Y 8·maxH·mxx × 8·maxV·myy, chroma CStride × padded rows, Gray 8mxx × 8myy; RGBA/CMYK have a 4wh Pix and scratch planes. On success dst gets Decode's Rect, strides, ratio and slices and is returned, DeepEqual to Decode apart from capacity (zero-size frames keep nil planes: DeepEqual distinguishes nil from empty). nil or another type gets new memory. A late APP0/APP14 that changes the type returns a new image after using dst's bytes as scratch; mixed gray/colour corpora should use DecodeInto. On error fields are unchanged; bytes within capacity may be overwritten. No SubImages, no concurrent use.

**Padding.** Interleaved sequential scans write every padded block. Decode leaves zero in blocks that non-interleaved scans skip (decode_scan.go:116-126), progressive blocks beyond `by*v<height`, `bx*h<width` (scan.go:388/404), and whole never-scanned planes. Phase 1 clears reused planes at the first SOS unless the scan is sequential with every component, or the image is gray (reader.go:390 forces h=v=1): baseline pays nothing, progressive about 2%. Phase 2 records each component's written rectangle (blocks; expanded pixels for flex) and clears only the L-shaped complement.

**DecodeInto, DecodeIntoRGBA** (go-webp's contract). dst is raw memory; Rect and Stride are ignored. If `cap(Pix) ≥ 4wh`, `Pix[:4wh]` is written in place without clearing, otherwise allocated. On success Pix (capacity kept), Stride = 4w and Rect = (0,0)-(w,h) are set and dst is returned; nil allocates. On error fields are unchanged. Phase 1 converts from scratch planes at EOI. Phase 2 converts per MCU row (Fancy lags one row) for a single interleaved baseline scan, with O(width) scratch, and re-decodes in plane mode on a second SOS or a late APP0/APP14 that changes the colour decision.

### 4.2 Formats and oracles

| Output | Definition | Oracle |
|---|---|---|
| Decode, IntoNative | `jpeg.Decode` | DeepEqual to `jpeg.Decode` and `image/jpeg.Decode`, equal error |
| Into*, Nearest | 444/422/420/440 and flex: `imageutil.DrawYCbCr`; 411/410: scalar `color.YCbCrToRGB` via `COffset`; Gray: Y,Y,Y,255; RGB: copy; CMYK/YCCK: `color.CMYKToRGB` | `draw.Draw(dst, b, m, b.Min, draw.Src)` into `*image.RGBA` and `*image.NRGBA` (same bytes: opaque) |
| Fancy | `ycc.Fancy*Ref` (§6), then `color.YCbCrToRGB` | the Refs composed; PSNR vs djpeg as sanity only |
| IntoGray | §3.1 | Decode's Y rows, or `draw.Draw` |

Phase 1 converters are these definitions (equal by construction) and become the phase 2 Refs.

### 4.3 UseThreads: decode

**Guarantee.** For any input, budget, GOMAXPROCS and thresholds: a DeepEqual image, an equal error and the same buffer use as serial. Every block runs the same kernel with the same table at the same offset; helpers never decide errors. Per sequential scan (H6): RST groups if usable, else the pipeline from `xPipeMinBlocks` blocks, else the unchanged loop; progressive scans stay serial. At EOI the progressive final pass and packed conversion run in bands.

**RST groups.** After the SOS header, find FF D0–D7 a word at a time (as decode_huffman.go:397; entropy 0xFF is always stuffed). Usable: exactly ceil(nMCU/ri)−1 markers before any other marker, cyclic, no FF fill (non-FF garbage is fine; serial `findRST` skips it). Groups of at least 4 intervals and 250 µs run on helpers, each on a private core copy (own bits, bytes, eobRun, DC, decUndo; shared huff with prebuilt LUTs, decQuant and planes, block-disjoint), over `data[start:end]` with end including the closing FF Dn, so exact-path reads and errors are serial's (EOF would turn `errMissingFF00` into `errShortHuffmanData`). `readByteStuffedByte` never consumes FF Dn, so no helper reads past its slice. `xScanSeqRange` copies `decScanSeq`'s loop over an MCU range; non-interleaved scans start at raster block mcuStart·hi·vi, keeping the restart-count quirk and skips. The caller decodes the last group from just after the preceding RST, so the segment loop resumes at serial's position. Any helper error: join, restore scan-start state, rerun serially (exact error). Equivalent because serial resets bits, DC and eobRun at each RST and reads the same bytes.

**Pipeline.** `xScanSeqPipe` is `decScanSeq` with `b = &slot.blk[k]` and the store replaced by `slot.pos[k] = ci<<30 | by<<15 | bx`; the helper runs `DequantIDCTStore` (`reconstructBlock` for flex) per entry, so interleaved, non-interleaved and flex scans all pipeline. int32 coefficients, 3 slots of about 100 µs (at most 512 KB), batches ramping 1, 2, 4 MCU rows and halving at the tail, go-webp `handOff`. The helper re-zeroes blocks (SIMD kernels leave `b` intact); caller-side zeroing is benchmarked against it for cross-CCX ping-pong. RST, the exact fallback and errors stay on the caller, which joins at scan end (the barrier before DQT/DHT). Ceiling 1/(entropy share): 1.47x at 4:2:0, 1.26x gray; dropped if it gains under 10% on EPYC. `sharedLLC` gates only this stage, and only if unpinned EPYC loses to single-L3 pinned.

**Progressive.** Scans stay serial; `xReconstructRows(ci, by0, by1)` (a copy of scan.go:376-412) runs over atomically claimed (component, row band) items with the final `decQuant`: at most about 1.1x. **Packed conversion** is per-pixel pure: bands of at least 64 rows.

### 4.4 UseThreads: encode (phase 3)

Eligible: pure sources (RGBA, NRGBA, YCbCr, Gray and the scalar-row types Gray16, Alpha, Alpha16, RGBA64, NRGBA64, CMYK, Paletted, NYCbCrA) with at least 2 bands; At-read images stay serial (read order, panics). Each band (≥ 8 MCU rows, ≥ 250 µs) runs on its own encoder clone with shared read-only tables: convert, FDCT+quantize, keep MCU 0's blocks and nz maps aside, code MCU 1 onward with `encCodeRaw` (`encCode` without the stuffing branch, encode_huff.go:154-159) into unstuffed 64-bit words, and record the bit length and last `dc[3]`. The merger, in band order, codes MCU 0 through the unchanged `encCode` with the carried DC predictors, then shift-appends the words through the same 0xFF test and `encPutWordFF` (stuffing must happen here: byte boundaries depend on the accumulated bit count); `encFinish` runs once. Bytes equal serial, which equals `jpeg.Encode` at zero options; the merge is O(output), about 1%, and streams. Rejected: parallel quantize plus serial Huffman (Huffman is about 37% of a 1.49 ms encode: a 2.7x cap and a 3 B/px coefficient store). With RestartInterval, interval-aligned bands just concatenate.

### 4.5 Helper budget and thresholds

`internal/workers` (go-webp): `Limit()` = GOMAXPROCS−1, re-read per call; `TryAcquire` never blocks and a nil `Spawn` means the caller works; `Task.Wait` re-raises panics; `handOff` yields only to parked targets with spare Ps. jpegdec and jpegenc share one budget, separate from go-webp's (documented); no exported knob (Q3). Thresholds live in `x_knobs.go`, derived from per-stage, per-level ns/block estimates calibrated in 1E; tests set them to 0.

| Stage | Start |
|---|---|
| any fan-out | ≥1 ms total, ≥250 µs per helper |
| pipeline | ≥16 384 blocks (≈0.7 MP at 4:2:0) |
| RST groups | ≥4 intervals |
| conversion | ≥64 rows per band |
| encoder | ≥2 bands of ≥8 MCU rows, ≥2 ms |

### 4.6 Context, limits, errors

**Context.** nil means Background; `Done()==nil` means no checks; an already-done ctx returns before reading r. The caller polls `ctx.Err()` in every `xSliceReader.Read` (each 4 KB of input: all scan types, loops untouched), per pipeline batch, per group or band claim, and per encoder strip and merge; helpers watch an atomic `stop`. `Read` returns `(0, err)` because `fill()` drops errors when n > 0. The call returns `ctx.Err()` unwrapped after helpers exit; an observed cancellation wins over errors it caused.

**Limits.** MaxPixels after `processSOF` (H2; a 65535² header allocates under 1 KB); MaxScans at SOS number MaxScans+1 and MaxMemory before `makeImg` (H3). A value equal to the limit passes.

**Errors.** `FormatError`/`UnsupportedError` as `jpeg.Decode` on the same bytes; read errors verbatim; `*LimitError`. jpegenc: option errors, `ErrReleased`, writer errors, `jpeg.Encode`'s "image is too large to encode".

## 5. Internal changes

### 5.1 Phase 0
1. **Error variables** (own commit): `var errMissingFF00 error = FormatError(…)` (reader.go:232), likewise `errShortHuffmanData` (huffman.go:50). Same values, no 16 B boxing per scan end or RST (444q92: 200 → about 11 allocs, in `jpeg` too). G1 is waived for their returners; G2 applies.
2. **Move**: `git mv` reader, scan, huffman, decode_*, dct, writer, encode_* and white-box tests to `internal/jpeg`. `jpeg/jpeg.go` keeps the aliases (FormatError, UnsupportedError, Options, Reader), DefaultQuality, one-line wrappers and `RegisterFormat` (reader.go:857); compat and fuzz tests stay in `jpeg/`.
3. **Scaffolding**: H1–H8, the `layout()` split, `x_ext.go`, `x_knobs.go`, phase 1 stubs. `BenchmarkDecodeReuse` uses `layout()` (today it skips flex files: a preset img3 leaves flex false).

### 5.2 Decoder hooks (nil-guarded; none per block or MCU row)

| # | Where | Change | Runs per |
|---|---|---|---|
| H1 | reader.go:109-173 | `ext *extState` (14 936 B, same 16 KB class) | — |
| H2 | reader.go:631 | `if err == nil && d.ext != nil { err = d.ext.sof(d) }` | SOF |
| H3 | reader.go:651 | `d.ext.sos(d)` before `processSOS` | SOS |
| H4 | scan.go:14-59, 158 | `makeImg` = `layout()` (flex, ratio, sizes) + alloc; `d.ext.makeImg` places planes | image |
| H5 | scan.go:165 | `d.ext.coeffs(ci, n)` instead of `make`; sets `decNZ`, `decNZValid` | component |
| H6 | scan.go:171-174 | `if d.ext != nil { return d.ext.scan(d, …) }` | scan |
| H7 | reader.go:676-680 | `d.ext.reconstruct(d)` | image |
| H8 | reader.go:681-692 | `if d.ext != nil { return d.ext.output(d) }` | image |

Only `core.NewXDecoder`, called only by jpegdec, fills `extState`, so drop-in binaries link no `x_` code. Byte-identical under G1: `decBlockSeq`, `decodeHuffman`, `decBlockExact`, `decScanSeq`, `decScanProg`, decode_progressive.go, `reconstructProgressiveImage`, `reconstructBlock`, `DequantIDCTStore`. New files: `x_decoder.go` (XDecoder, reset, readAll, limits, ctx, dispatch), `x_output.go` (native output into dst via copies of `convertToRGB`/`applyBlack` writing into given memory; packed converters), `x_padding.go`, `x_rst.go`, `x_pipe.go`, `x_bands.go`.

### 5.3 Encoder
No drop-in encoder file changes after phase 0. `SubsamplingAuto` without threads or 3b options calls the core `Encode`. `x_enc.go` copies `Encode`'s front end with its own pool (`encPool`'s quality cache at writer.go:401 is never poisoned), `xWriteSOF` with sampling factors (writer.go:307 hard-codes 0x22), DRI after DHT and metadata after SOI. `x_enc_strip.go` uses strips of 8·Vmax rows: 4:4:4 via `ycc.RGBAToYCbCr`, 4:2:2 via `Downsample2x2(row,row)` = (a+b+1)>>1, 4:4:0 via `encAvg`, Gray as Y only, Source as plane copy; `encCode` is reused unchanged. Append uses an `appendWriter` in `encOutWriter` mode. `x_enc_raw.go`/`x_enc_bands.go` hold the raw coder and merger. OptimizeHuffman (3b): Annex K.2 tables (16-bit limit, all-ones code reserved) covering every occurring symbol; an AC size above 10 (possible at q=100) falls back to the standard tables.

### 5.4 Drop-in gates (phase 0 and every change to shared code)
- **G1** per-function TEXT diff of `-gcflags=-S` (package path normalised) for §5.2's list plus `encCode`, `encColor`, `encPair*`, `encQuant`, `encGray`, and a `-m=2` diff.
- **G2** no benchstat median regression ≥1% at p<0.05, 10 rotated rounds: M5 NEON and purego; EPYC AVX-512, AVX2, SSE4.1, Go, purego (`taskset -c 2`); CompatDecode/Encode, DecodeBaseline/Progressive/Reuse, DecEntropy, DecSmall, EncEntropy, EncTypes, EncSmall, EncodeRGBA/YCbCr.
- **G3** full suite, corpus DeepEqual, `TestEncAllocs` 0, no allocation count rises.
- **G4** `unsafe.Sizeof(decoder{}) ≤ 16384`.
- **G5** drop-in-only binary: no `internal/jpeg` symbols with the opt-in prefixes (`go tool nm`), size within 0.5%.

## 6. New kernels

Each kernel has a scalar Go Ref (its definition) plus Go (purego/generic), NEON, SSE4.1, AVX2 and AVX-512 versions in new files, dispatched by row length like `kernelLevel` (ycc_amd64.go:63-75).

**Decode (phase 2):** `YCbCrToRGBA` (4:4:4 and flex; 4:4:0 with chroma row y>>1), `YCbCrToRGBAH2` (chroma at i>>1: 4:2:2, 4:2:0), `GrayToRGBA`, and `FancyH2V1`, `FancyH2V2(near, far)`, `FancyH1V2` feeding `YCbCrToRGBA`. Arithmetic is `color.YCbCrToRGB` in 32-bit lanes: yy = y·0x10101, r = yy+91881·cr′, g = yy−22554·cb′−46802·cr′, b = yy+116130·cb′; x<0 → 0, x≥2²⁴ → 255, else x>>16. int16 splits for PMADDWD/SMLAL: 91881 = 2¹⁶+26345, 116130 = 2¹⁷−14942, 46802 = 2¹⁶−18734. NEON `SQSHRUN #16`+`UQXTN` and x86 `PSRAD`+`PACKSSDW`+`PACKUSWB` reproduce the clamp. VPDPWSSD only when cpuinfo reports AVX512_VNNI.

**Fancy Ref** (libjpeg-turbo 3.x jdsample.c, revision cited):
- h2v1: out[2i] = (3c[i]+c[i−1]+1)>>2, out[2i+1] = (3c[i]+c[i+1]+2)>>2; out[0] = c[0], out[2n−1] = c[n−1].
- h2v2: s[i] = 3·near[i]+far[i] (far: row above for the upper output row, below for the lower; edge rows are their own neighbours); out[2i] = (3s[i]+s[i−1]+8)>>4, out[2i+1] = (3s[i]+s[i+1]+7)>>4; out[0] = (4s[0]+8)>>4, out[2n−1] = (4s[n−1]+7)>>4.
- h1v2: (3·near+far+1)>>2 upper row, +2 lower row.

**Tests:** `YCbCrToRGBA` on all 2²⁴ triples at every level (sampled under race); h2v1 on all 2¹⁶ (c, neighbour) pairs plus n = 1..3; h2v2 on all (near, far) pairs and all s pairs in [0,1020]²; lengths 0..300 × offsets 0..63 with guard pages; `JPEG_TURBO_LEVEL` differential runs and `FuzzLevelKernels`.

**Encode (phase 3):** `RGBAToY`/`NRGBAToY` (= Y of `RGBAToYCbCrRef`), `RGBAToYCbCr422` (= 4:4:4 then `Downsample2x2(row,row)`), `Avg2Rows` (PAVGB/URHADD, = `encAvg`). **Phase 4:** `DequantIDCT{4,2,1}Store`; 1×1 must equal clamp(((dc·q0+4)>>3)+128) where it does not wrap.

## 7. Tests

| Feature | Oracle and matrix |
|---|---|
| Decode, GetFeatures | DeepEqual to `jpeg.Decode` and `image/jpeg.Decode`, equal error, over testdata, the 1120-file corpus (base/opt/prog/progrst/rst1/rst3 per sampling), bench files, every truncation and 1-byte corruption of small files; every level and purego. GetFeatures vs DecodeConfig. |
| IntoNative | dst nil, fresh, dirty (0xA5, bogus Rect/stride/ratio, per-plane cap n−1, n, n+4096), wrong type, another file's result; `&plane[0]` kept when it fits; A→B→A over shuffled corpus permutations; fields unchanged on error; late APP14. |
| Into, IntoRGBA | bytes == `draw.Draw(…, draw.Src)` for every file incl. CMYK, YCCK, RGB, gray, 4:1:1, flex; go-webp `dirty()` checks (same dst, Rect, Stride, cap). |
| UseThreads | == serial with thresholds 0 × budget {exhausted, 1, 2, 4, 8} × GOMAXPROCS {1, 2, 4, NumCPU} × batch {1, 2, 7, 64, max}; asserts which stages fanned out; marker mutations (missing, reordered, duplicate, FF fill, extra marker, garbage) give serial's result; helper panics re-raised; `checkNoLeak`. |
| Context, limits | `countdownCtx` cancels at every poll index; limit passes, limit+1 fails; a huge header allocates under 1 KB. |
| Allocs (not under race) | Reset+Into: 0 on baseline, progressive, RST files; threads ≤4 per helper; warm package functions ≤2. |
| jpegenc | zero options == `jpeg.Encode(nil)` and image/jpeg bytes, 16 types × sizes 1..70; threads == serial at band boundaries ±1, widths 1..64, 2/3/7 bands; subsampling == a test-only reference encoder (stdlib writer generalised, `FDCTQuantRef`); Append(prefix) == prefix+Encode; RST and OptimizeHuffman decode (image/jpeg) DeepEqual to the plain encode. |

Fuzz (an hour per target before a phase ships): `FuzzDecoder` (serial, threaded at thresholds 0, Into with a dirty dst, against `jpeg.Decode`/`draw.Draw`) and `FuzzEncoder` (threads vs serial, zero options vs `jpeg.Encode`). `make race` runs all threaded tests; `SetLevel` never runs while helpers do.

## 8. Benchmarks

go-webp's `benchmarks/` suite: `timed()` (allocs, getrusage cpu-ns/op), Sat* via RunParallel, peak RSS, `run.sh` (10 rotated rounds, benchstat). Columns: image/jpeg, jpeg, jpegdec, +IntoNative, +threads, Into vs Decode+draw (±threads); the encoder likewise plus 4:4:4; purego. Inputs: testdata/bench, testdata/photo-960x1280.jpg (4:4:4 q92, DRI 120, 160 intervals), a 12 MP photo with and without DRI, 512² and 256². M5 Pro at NEON and purego; EPYC 8124P at AVX-512, AVX2 and purego, single-thread under `taskset -c 2`, threads pinned to one L3 and unpinned, with `lscpu -C` recorded.

M5 "today" is measured; the rest is estimated.

| Workload | Today | Expected | Why |
|---|---|---|---|
| IntoNative 420q75 960×1280 | 1.33 ms, 11 allocs, 1.88 MB | 0 allocs, −3..−8% | no first touch of planes |
| IntoNative progressive | 4.67 ms, 21 allocs, 9.49 MB | 0 allocs, −15..−25% | 29% madvise/allocSpan |
| 444q92 / 422q92rst | 200 / 49 allocs | 0 | error vars + reuse |
| Into NRGBA vs Decode+draw | 7.8 ms | P1 ≈3.4, P2 ≈1.5 ms | draw's NRGBA path is generic |
| IntoRGBA vs Decode+draw | 3.4 ms, 6.8 MB | P1 ≈3.3 ms/0 B, P2 ≈1.5 ms | SIMD replaces scalar 2.1 ms |
| Threads 420q85 1920×2560 | 5.30 ms | 4.0–4.4 ms, +5–15% CPU | 1.47x ceiling |
| Threads gray 1920×2560 | 3.94 ms | ≤1.15x | 1.26x ceiling |
| Threads 444q92 | — | 5–7x, 8 helpers | 160 independent intervals |
| Threads 422q92rst | 2.32 ms | 3–5x | 40 intervals |
| Threads IntoRGBA 960×1280 | 3.4 ms | P1 ≈1.6, P2 ≈1.1 ms | conversion bands |
| Threads progressive | 4.67 ms | ≤1.1x | final pass is 8% |
| Encode RGBA threads | 1.49 ms | 2–3x; 3–5x ≥5 MP | only the merge is serial |
| Saturated | — | reuse +10–30%; threads 0..−10% | allocation pressure; helpers rarely free |

EPYC single-thread ratios should match; the pinned/unpinned pair decides the LLC gate.

## 9. Phased plan

Only phase 0 edits existing files; afterwards a track creates files or edits files it owns (tests included). A track merges with its oracles green under default, purego and race, G1–G5 for any shared code, and numbers from both machines.

**Phase 0 (3–4 days)**

| Track | Owns | Content |
|---|---|---|
| 0A (serial) | `jpeg/**`, moved files, `x_ext.go`, `x_knobs.go`, phase 1 stubs, `Makefile`, `_tools/gates/` | error vars, move and facade, H1–H8, `layout()`, gate scripts |
| 0B | `internal/workers/`, `internal/bufpool/`, `internal/cpuinfo/llc*.go` | go-webp ports, test helpers |
| 0C | `benchmarks/` (not `results/`) | suite, `run.sh` |

**Phase 1: UseThreads + DecodeInto (≈3 weeks, parallel)**

| Track | Owns | Content |
|---|---|---|
| 1A API | `jpegdec/**`, `x_decoder.go`, `x_output.go`, `x_padding.go` | Options, Reset, GetFeatures, Limits, ctx, Into variants (Go converters), package functions, thread-matrix test |
| 1B RST | `x_rst.go`, `_tools/gencorpus` | pre-scan, groups, fallback, larger RST files |
| 1C Pipeline | `x_pipe.go` | ring, `handOff`, zeroing experiment |
| 1D Bands | `x_bands.go` | parallel-for, progressive final pass, conversion bands |
| 1E Calibration (after 1A–1D) | `benchmarks/**`, `x_knobs.go` defaults, `README.md`, `Makefile` | both machines, thresholds, LLC decision |

Stub contract fixed by 0A (a stub returns `done=false` or runs serially, so 1A ships alone):
```go
func (x *extState) scanRST(d *decoder, s *xScan) (done bool, err error)  // x_rst.go
func (x *extState) scanPipe(d *decoder, s *xScan) (done bool, err error) // x_pipe.go
func (x *extState) reconstruct(d *decoder) error                        // x_bands.go
func (x *extState) parallel(n int, cost time.Duration, item func(i int)) // x_bands.go
```

**Phase 2: packed kernels (2–3 weeks).** 2A and 2B can start right after phase 0; 2C uses the Refs until kernels land.

| Track | Owns |
|---|---|
| 2A colour kernels | `internal/ycc/dec_*`, `dispatch_dec.go` |
| 2B fancy kernels | `internal/ycc/fancy_*` |
| 2C fused output, Gray, Fancy | `x_fused.go`, `x_gray.go`, `jpegdec/gray.go`, `jpegdec/options.go` |
| 2D exact padding | `x_padding.go` |

**Phase 3: encoder (3 weeks + 1–2 for 3b; may start after phase 0, parallel with phases 1–2)**

| Track | Owns |
|---|---|
| 3A API, serial | `jpegenc/**`, `x_enc.go`, `x_enc_strip.go`, `x_enc_append.go` |
| 3B threads | `x_enc_raw.go`, `x_enc_bands.go` |
| 3C kernels | `internal/ycc/enc_x_*`, `dispatch_enc_x.go` |
| 3D 3b (after 3A) | `x_enc_opt.go`, `x_enc_meta.go`, `x_enc_rst.go`; takes over `x_enc_strip.go` |

**Phase 4 (on demand):** DCT scaling (1/2, 1/4, 1/8), Crop with a real `image.Rectangle`, ReadHeader (ICC/EXIF/XMP) and AutoOrient, DecodeToBuffer with stride, BGRA/RGB, RST-parallel progressive.

## 10. Open questions

1. Package names: `jpegdec`/`jpegenc`, or go-webp's `decoder`/`encoder` (aliases needed when both are imported)?
2. Is the changed reflect `PkgPath` of `jpeg.FormatError` acceptable?
3. Export a helper-budget knob now, or wait for a request?
4. If only one track can follow phase 1: decode kernels (phase 2) or the encoder (phase 3)?
5. Is Fancy upsampling worth doing, given it matches libjpeg's filter but never djpeg's pixels?
