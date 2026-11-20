package avatar

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestMakeCropsAndScales(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 800, 400))
	for y := 0; y < 400; y++ {
		for x := 0; x < 800; x++ {
			src.Set(x, y, color.RGBA{uint8(x), uint8(y), 99, 255})
		}
	}
	var b bytes.Buffer
	_ = jpeg.Encode(&b, src, nil)
	out, err := Make(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != Size || img.Bounds().Dy() != Size {
		t.Fatalf("got %v", img.Bounds())
	}
}

func TestMakeSmallStaysSmall(t *testing.T) {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 40, 60)))
	out, err := Make(b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(out))
	if img.Bounds().Dx() != 40 || img.Bounds().Dy() != 40 {
		t.Fatalf("got %v", img.Bounds())
	}
}

func TestMakeRefusesNonImages(t *testing.T) {
	for _, b := range [][]byte{[]byte("<svg xmlns='http://www.w3.org/2000/svg'/>"), []byte("hello"), {0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0}} {
		if _, err := Make(b); err == nil {
			t.Errorf("accepted %q", b)
		}
	}
}
