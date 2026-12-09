package statusapi

import (
	"testing"

	"rsc.io/qr"
)

func TestQRImageFillsCanvas(t *testing.T) {
	c, err := qr.Encode("2@abcdefghijklmnopqrstuvwxyz0123456789,ABCDEFGHIJKLMNOPQRSTUV,abcdefghijklmnop", qr.M)
	if err != nil {
		t.Fatal(err)
	}
	img := qrImage(c, 8, 4)
	b := img.Bounds()
	// a dark module must exist near the far corner (finder pattern bottom-left / top-right)
	r, _, _, _ := img.At(b.Max.X-4*8-2, 4*8+2).RGBA()
	if r != 0 {
		t.Fatalf("top-right finder not dark: QR not drawn across the full canvas (%v)", b)
	}
}
