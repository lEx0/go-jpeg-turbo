#!/usr/bin/env bash
# Makes the progressive inputs of the benchmarks (suite/progressive.go) with
# libjpeg-turbo's jpegtran and cjpeg, which must be in PATH:
#
#   benchmarks/gen.sh           # the 12 MP inputs (run.sh with PROG=1 runs it)
#   benchmarks/gen.sh commit    # those, and the committed 960x1280 inputs again
#
# Every input is a lossless jpegtran transcode of a sequential file made
# from the generated 12 MP photo (suite/data.go; gendata makes it first if
# it is not there), so that it holds the coefficients of that file:
#
#   - 4:2:0: the photo's q90 JPEG, image/jpeg's encode;
#   - gray: image/jpeg's q90 encode of the photo converted to *image.Gray;
#   - 4:4:4: cjpeg's q90 encode with -sample 1x1, since no Go encoder
#     writes 4:4:4 yet (jpegenc will, track 3A of docs/extended-api.md).
#
# The 12 MP inputs, and the 4:4:4 and gray files they come from, go into
# the data directory ($JPEG_BENCH_DATA, or benchmarks/data), next to the
# photo. A file there with the reference SHA-256 below is kept, any other
# made again; a newly made file that differs (another libjpeg-turbo than
# 3.2.0, which made the references, or another Go release's image/jpeg) is
# reported, since then other machines measure other bytes. gen.sh prints
# the size and the SHA-256 of each, which run.sh records in env.txt.
#
# The committed 960x1280 inputs in benchmarks/data/prog are crops of the
# sequential 12 MP files at (480, 640), the middle of the photo before
# data.go tiles it, made progressive in the same jpegtran call. git diff
# shows whether remaking them changed them.
#
# Once jpegenc writes progressive files (track PE1), its encodes of the
# photo's pixels replace the cjpeg and jpegtran steps of the 12 MP inputs.
# By contract its files equal jpegtran's of its sequential encode from SOF2
# to EOI (C-E2), and that encode is image/jpeg's (C-E0): the 4:2:0 and gray
# inputs keep their scans and only their headers (and reference sums)
# change, while the 4:4:4 ones get jpegenc's coefficients.
set -euo pipefail

usage() { echo "usage: gen.sh [commit]" >&2; }

case ${JPEG_BENCH_DATA:-} in
"" | /*) ;;
*) export JPEG_BENCH_DATA=$PWD/$JPEG_BENCH_DATA ;;
esac
cd "$(dirname "$0")"

COMMIT=0
case $# in
0) ;;
1)
	if [ "$1" != commit ]; then
		usage
		exit 2
	fi
	COMMIT=1
	;;
*)
	usage
	exit 2
	;;
esac

for t in jpegtran cjpeg; do
	if ! command -v "$t" >/dev/null; then
		echo "gen.sh: $t not found; install libjpeg-turbo (3.2.0 made the reference files)" >&2
		exit 1
	fi
done
if command -v sha256sum >/dev/null; then
	sha256() { sha256sum "$1" | cut -d' ' -f1; }
else
	sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
go build -o "$tmp/gendata" ./gendata
gendata() { "$tmp/gendata" "$@"; }
DATA=$(gendata dir)

# The spectral-selection-only script: the scans of libjpeg's default
# progressive script for three components (jcparam.c,
# jpeg_simple_progression) in its order, without successive
# approximation, so every coefficient is sent once and there are no
# refinement scans.
cat >"$tmp/spectral.txt" <<'EOF'
0,1,2: 0-0, 0, 0;
0: 1-5, 0, 0;
2: 1-63, 0, 0;
1: 1-63, 0, 0;
0: 6-63, 0, 0;
EOF

# out FILE COMMAND...: runs COMMAND with its standard output into FILE,
# through a temporary file and a rename, so that a benchmark process never
# reads half a file.
out() {
	local f=$1
	shift
	"$@" >"$f.$$.tmp" || {
		rm -f "$f.$$.tmp"
		return 1
	}
	mv "$f.$$.tmp" "$f"
}

# cached FILE SUM COMMAND...: unless FILE is there with the SHA-256 SUM,
# makes it with COMMAND (see out); then prints its size and SHA-256.
cached() {
	local f=$1 want=$2 got match
	shift 2
	if [ ! -f "$f" ] || [ "$(sha256 "$f")" != "$want" ]; then
		out "$f" "$@"
	fi
	got=$(sha256 "$f")
	match="the reference"
	if [ "$got" != "$want" ]; then
		match="NOT the reference $want"
		echo "gen.sh: made $f with SHA-256 $got, not the reference $want:" \
			"other machines measure other bytes ($(jpegtran -version 2>&1 | head -1))" >&2
	fi
	echo "$(basename "$f"): $(wc -c <"$f" | tr -d ' ') bytes, sha256 $got ($match)"
}

photo420() { gendata jpeg; }
photo444() { gendata ppm | cjpeg -quality 90 -sample 1x1; }
photogray() { gendata gray; }
# jt SOURCE ARGS...: jpegtran ARGS of the file SOURCE writes (photo420 or a
# file name), metadata left out.
jt() {
	local src=$1
	shift
	if [ "$src" = photo420 ]; then
		photo420 | jpegtran -copy none "$@"
	else
		jpegtran -copy none "$@" "$src"
	fi
}

P=$DATA/photo-4000x3000-q90
cached "$P-444.jpg" 3c2ba39b9d358ab5d7b9e0d24d3beb92e0e9439cc336345126fa20c0ccd7cc34 photo444
cached "$P-gray.jpg" f88b1d5cfd5b92807c64d62893d760bfb266eafcc86e38877e62ddcb36813824 photogray
cached "$P-420-prog.jpg" 18702809e8951162a4784f78d9833cd224561414bb5ac9a07b0932172b09b6c3 jt photo420 -progressive
cached "$P-444-prog.jpg" d0e60def54a7e71a83155701fe32018ab56d1cafa7da666c7e471ca642da2bea jt "$P-444.jpg" -progressive
cached "$P-gray-prog.jpg" b3afca5c3b38b767b2f18782bbcd196358a84a46309b0d0bd249543bc00c8547 jt "$P-gray.jpg" -progressive
cached "$P-420-prog-spectral.jpg" 72138db581519e64768c015beafc7f3b4d1bb5bca72e91c244d24ac441bf3586 jt photo420 -scans "$tmp/spectral.txt"

if [ "$COMMIT" = 1 ]; then
	C=data/prog/photo-960x1280-q90
	crop=(-crop 960x1280+480+640)
	mkdir -p data/prog
	out "$C-420-prog.jpg" jt photo420 "${crop[@]}" -progressive
	out "$C-444-prog.jpg" jt "$P-444.jpg" "${crop[@]}" -progressive
	out "$C-gray-prog.jpg" jt "$P-gray.jpg" "${crop[@]}" -progressive
	out "$C-420-prog-spectral.jpg" jt photo420 "${crop[@]}" -scans "$tmp/spectral.txt"
	# A restart marker after every MCU row (120 MCUs in every scan).
	out "$C-444-prog-rst.jpg" jt "$P-444.jpg" "${crop[@]}" -progressive -restart 1
	for f in "$C"-*.jpg; do
		echo "prog/$(basename "$f"): $(wc -c <"$f" | tr -d ' ') bytes, sha256 $(sha256 "$f")"
	done
fi
