package server

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"rsc.io/qr"
)

// TestQRImage paints the runs of the image's path again and compares them with the code, within its empty border.
func TestQRImage(t *testing.T) {
	const text = "https://cloud.example.test/pair#code=7K3M-9QXA-T2VD"
	image, err := qrImage(text, `a "label"`)
	if err != nil {
		t.Fatal(err)
	}
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		t.Fatal(err)
	}
	size := code.Size + 8
	if !strings.Contains(string(image), fmt.Sprintf(`viewBox="0 0 %d %d"`, size, size)) || !strings.Contains(string(image), `aria-label="a &#34;label&#34;"`) {
		t.Fatalf("image %s", image)
	}
	black := map[[2]int]bool{}
	for _, run := range regexp.MustCompile(`M\d+ \d+h\d+v1h-\d+z`).FindAllString(string(image), -1) {
		var x, y, width, back int
		if _, err := fmt.Sscanf(run, "M%d %dh%dv1h-%dz", &x, &y, &width, &back); err != nil || width != back {
			t.Fatalf("run %q: %v", run, err)
		}
		for i := range width {
			black[[2]int{x + i, y}] = true
		}
	}
	for y := range size {
		for x := range size {
			if want := code.Black(x-4, y-4); black[[2]int{x, y}] != want {
				t.Fatalf("module %d, %d is black: %v, want %v", x, y, !want, want)
			}
		}
	}
}
