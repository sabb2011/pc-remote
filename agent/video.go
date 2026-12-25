package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"runtime"
	"sync"
)

const tile = 64

// frame is a captured picture, 4 bytes per pixel in BGRX order.
type frame struct {
	w, h int
	pix  []byte
}

// differ remembers what the viewer already has and finds what changed.
type differ struct {
	prev  frame
	rough []bool // tiles last sent in low quality, to be sharpened when idle
}

func (d *differ) reset() { d.prev = frame{}; d.rough = nil }

func (d *differ) grid() (int, int) { return (d.prev.w + tile - 1) / tile, (d.prev.h + tile - 1) / tile }

// changed returns the changed areas and stores f as the picture the viewer has.
func (d *differ) changed(f frame) []image.Rectangle {
	if f.w != d.prev.w || f.h != d.prev.h {
		d.prev = frame{f.w, f.h, append([]byte(nil), f.pix...)}
		cols, rows := d.grid()
		d.rough = make([]bool, cols*rows)
		all := make([]bool, cols*rows)
		for i := range all {
			all[i], d.rough[i] = true, true
		}
		return mergeTiles(all, cols, rows, f.w, f.h)
	}
	cols, rows := d.grid()
	dirty := make([]bool, cols*rows)
	stride, any := f.w*4, false
	for y := 0; y < f.h; y++ {
		a, b := f.pix[y*stride:(y+1)*stride], d.prev.pix[y*stride:(y+1)*stride]
		if bytes.Equal(a, b) {
			continue
		}
		any = true
		for c := 0; c < cols; c++ {
			x0, x1 := c*tile*4, min((c+1)*tile*4, stride)
			if i := y/tile*cols + c; !dirty[i] && !bytes.Equal(a[x0:x1], b[x0:x1]) {
				dirty[i], d.rough[i] = true, true
			}
		}
		copy(b, a)
	}
	if !any {
		return nil
	}
	return mergeTiles(dirty, cols, rows, f.w, f.h)
}

// sharpen returns the areas that still show a low quality picture.
func (d *differ) sharpen() []image.Rectangle {
	cols, rows := d.grid()
	r := mergeTiles(append([]bool(nil), d.rough...), cols, rows, d.prev.w, d.prev.h)
	clear(d.rough)
	return r
}

// mergeTiles joins marked tiles into rectangles of at most 8x4 tiles: large
// enough to compress well, small enough to encode on several cores.
func mergeTiles(m []bool, cols, rows, w, h int) []image.Rectangle {
	var out []image.Rectangle
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			if !m[r*cols+c] {
				continue
			}
			c1 := c + 1
			for c1 < cols && c1-c < 8 && m[r*cols+c1] {
				c1++
			}
			r1 := r + 1
		grow:
			for r1 < rows && r1-r < 4 {
				for x := c; x < c1; x++ {
					if !m[r1*cols+x] {
						break grow
					}
				}
				r1++
			}
			for y := r; y < r1; y++ {
				for x := c; x < c1; x++ {
					m[y*cols+x] = false
				}
			}
			out = append(out, image.Rect(c*tile, r*tile, min(c1*tile, w), min(r1*tile, h)))
		}
	}
	return out
}

func encodeRect(f frame, r image.Rectangle, quality int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for y := 0; y < r.Dy(); y++ {
		src := f.pix[((r.Min.Y+y)*f.w+r.Min.X)*4:][:r.Dx()*4]
		dst := img.Pix[y*img.Stride:][:r.Dx()*4]
		for i := 0; i+3 < len(src); i += 4 {
			dst[i], dst[i+1], dst[i+2], dst[i+3] = src[i+2], src[i+1], src[i], 255
		}
	}
	var buf bytes.Buffer
	jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality})
	return buf.Bytes()
}

func encodeRects(f frame, rects []image.Rectangle, quality int) [][]byte {
	out := make([][]byte, len(rects))
	sem := make(chan struct{}, max(1, runtime.NumCPU()-1))
	var wg sync.WaitGroup
	for i, r := range rects {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			out[i] = encodeRect(f, r, quality)
		}()
	}
	wg.Wait()
	return out
}

const chunkSize = 32 << 10

// Messages of the video channel (big endian):
//
//	1, frame u32, x y w h u16, total u32, offset u32, jpeg bytes
//	2, frame u32, w h u16                        end of the frame
func rectMessages(id uint32, r image.Rectangle, data []byte) [][]byte {
	var out [][]byte
	for off := 0; off < len(data); off += chunkSize {
		part := data[off:min(off+chunkSize, len(data))]
		b := make([]byte, 0, 21+len(part))
		b = append(b, 1)
		b = binary.BigEndian.AppendUint32(b, id)
		for _, v := range []int{r.Min.X, r.Min.Y, r.Dx(), r.Dy()} {
			b = binary.BigEndian.AppendUint16(b, uint16(v))
		}
		b = binary.BigEndian.AppendUint32(b, uint32(len(data)))
		b = binary.BigEndian.AppendUint32(b, uint32(off))
		out = append(out, append(b, part...))
	}
	return out
}

func endMessage(id uint32, w, h int) []byte {
	b := binary.BigEndian.AppendUint32([]byte{2}, id)
	b = binary.BigEndian.AppendUint16(b, uint16(w))
	return binary.BigEndian.AppendUint16(b, uint16(h))
}
