package preview

import (
	"image"
	"runtime"
	"testing"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

// Benchmarks for the 1080p publication path: DecodeInto refills the
// pipeline-private scratch (the per-frame decode work), snapshotYCbCr is
// the immutable publication copy added with the snapshot fix. Run natively
// for real numbers (the race detector slows everything 10–30×, D014):
//
//	go test -bench Benchmark1080 -benchmem -run '^$' ./internal/preview/
//
// benchSink keeps the last snapshot alive so the copy cannot be optimized
// away.
var benchSink image.Image

func benchFrame(cc domain.FOURCC, w, h int) domain.Frame {
	stride := w
	if cc == "UYVY" {
		stride = w * 2
	}

	// Packed 4:2:2 occupies stride*h; semi-planar/planar 4:2:0 adds the
	// chroma plane(s) (stride * h/2).
	size := stride*h + stride*(h/2)
	if cc == "UYVY" {
		size = stride * h
	}

	data := make([]byte, size)

	for i := range data {
		data[i] = byte(i)
	}

	return domain.Frame{
		Data: data,
		Layout: domain.FrameLayout{
			BufferType:   domain.BufferTypeVideoCapture,
			FourCC:       cc,
			Width:        w,
			Height:       h,
			BytesPerLine: stride,
			SizeImage:    stride * h,
		},
	}
}

func benchDecodeSnapshot(b *testing.B, cc domain.FOURCC) {
	f := benchFrame(cc, 1920, 1080)
	rd := For(cc).(ReusableDecoder)

	var scratch image.Image

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		img, err := rd.DecodeInto(f.Data, f.Layout, scratch)
		if err != nil {
			b.Fatal(err)
		}

		scratch = img
		benchSink = snapshotYCbCr(img.(*image.YCbCr))
	}

	runtime.KeepAlive(scratch)
}

func benchDecodeOnly(b *testing.B, cc domain.FOURCC) {
	f := benchFrame(cc, 1920, 1080)
	rd := For(cc).(ReusableDecoder)

	var scratch image.Image

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		img, err := rd.DecodeInto(f.Data, f.Layout, scratch)
		if err != nil {
			b.Fatal(err)
		}

		scratch = img
		benchSink = img
	}

	runtime.KeepAlive(scratch)
}

func Benchmark1080pUYVYDecodeSnapshot(b *testing.B) { benchDecodeSnapshot(b, "UYVY") }
func Benchmark1080pUYVYDecodeOnly(b *testing.B)     { benchDecodeOnly(b, "UYVY") }
func Benchmark1080pNV12DecodeSnapshot(b *testing.B) { benchDecodeSnapshot(b, "NV12") }
func Benchmark1080pNV12DecodeOnly(b *testing.B)     { benchDecodeOnly(b, "NV12") }
