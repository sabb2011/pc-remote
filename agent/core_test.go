package main

import (
	"bytes"
	"image/jpeg"
	"math/rand"
	"testing"
)

func TestSecrets(t *testing.T) {
	code := newCode()
	if len(code) != codeLen || normalizeCode(prettyCode(code)) != code {
		t.Fatalf("bad code %q", code)
	}
	a, _ := deriveSecrets(code)
	b, _ := deriveSecrets(newCode())
	msg := a.seal([]byte("hi"), "x")
	if p, err := a.open(msg, "x"); err != nil || string(p) != "hi" {
		t.Error("cannot open own message")
	}
	if _, err := a.open(msg, "y"); err == nil {
		t.Error("wrong direction accepted")
	}
	if _, err := b.open(msg, "x"); err == nil {
		t.Error("wrong code accepted")
	}
}

// Applying the reported rectangles must always reproduce the source.
func TestDifferCoversEveryChange(t *testing.T) {
	const w, h = 333, 211
	f := frame{w, h, make([]byte, w*h*4)}
	have := make([]byte, len(f.pix))
	var d differ
	for n := range 60 {
		for i := 0; n > 0 && i < n%5; i++ {
			f.pix[rand.Intn(len(f.pix))]++
		}
		for _, r := range d.changed(f) {
			for y := r.Min.Y; y < r.Max.Y; y++ {
				copy(have[(y*w+r.Min.X)*4:(y*w+r.Max.X)*4], f.pix[(y*w+r.Min.X)*4:])
			}
		}
		if !bytes.Equal(have, f.pix) {
			t.Fatalf("step %d: viewer differs", n)
		}
	}
	if d.sharpen() == nil || d.sharpen() != nil {
		t.Error("sharpen must run exactly once")
	}
}

func TestEncode(t *testing.T) {
	f := frame{100, 80, bytes.Repeat([]byte{200, 30, 10, 0}, 8000)} // blue in BGRX
	d := differ{}
	rects := d.changed(f)
	for i, b := range encodeRects(f, rects, 90) {
		img, err := jpeg.Decode(bytes.NewReader(b))
		if err != nil || img.Bounds().Dx() != rects[i].Dx() {
			t.Fatal(err)
		}
		if r, _, bl, _ := img.At(5, 5).RGBA(); r>>8 > 30 || bl>>8 < 180 {
			t.Error("colours are swapped")
		}
	}
}

func BenchmarkFullFrame1080p(b *testing.B) {
	f := frame{1920, 1080, make([]byte, 1920*1080*4)}
	rand.Read(f.pix[:len(f.pix)/8])
	for range b.N {
		var d differ
		encodeRects(f, d.changed(f), 60)
	}
}
