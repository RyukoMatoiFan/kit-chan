// genart renders the original Kit-chan placeholder artwork (a chibi
// "whale-girl" mascot) from a hand-drawn ASCII pixel map and writes
// assets/kit-chan.png. Run from the repository root:
//
//	go run ./tools/genart
//
// The background uses pure magenta (#FF00FF) so the app can key it out
// with SetLayeredWindowAttributes(LWA_COLORKEY).
package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
)

const scale = 2 // 48x48 map -> 96x96 png

var palette = map[rune]color.RGBA{
	'.': {0xFF, 0x00, 0xFF, 0xFF}, // chroma key (transparent in-app)
	'O': {0x22, 0x30, 0x4A, 0xFF}, // outline, deep navy
	'B': {0x5B, 0x9B, 0xD9, 0xFF}, // body blue
	'D': {0x41, 0x77, 0xB4, 0xFF}, // body shade
	'V': {0xE3, 0xF1, 0xFC, 0xFF}, // belly
	'E': {0xFF, 0xFF, 0xFF, 0xFF}, // eye white / highlight
	'P': {0x1B, 0x24, 0x34, 0xFF}, // pupil
	'R': {0xF2, 0xA7, 0xBC, 0xFF}, // blush
	'H': {0x2F, 0x3B, 0x5C, 0xFF}, // hair indigo
	'L': {0x46, 0x55, 0x7E, 0xFF}, // hair light
	'W': {0x9A, 0xD9, 0xF2, 0xFF}, // spout water
	'w': {0xCD, 0xEF, 0xFA, 0xFF}, // water light
	'M': {0x8A, 0x4A, 0x5C, 0xFF}, // mouth
	'S': {0x22, 0x30, 0x4A, 0xFF}, // blowhole slit (same as outline)
	'A': {0xFF, 0xD1, 0x66, 0xFF}, // star hairpin
	'F': {0x4E, 0x8C, 0xC6, 0xFF}, // flipper mid-tone
	'T': {0x4E, 0x8C, 0xC6, 0xFF}, // tail mid-tone
}

// 48x48 pixel map: a front-facing chibi whale-girl with a water
// fountain spout, indigo bangs, star hairpin, big eyes, blush, side
// flippers, light belly and a small tail curling out lower-left.
var art = []string{
	"..................W.....W.....W.................",
	"...................W....W....W..................",
	"....................W...W...W...................",
	".....................W..W..W....................",
	".......................WW.......................",
	".......................WW.......................",
	".................OOOOOOOOOOOOOO.................",
	"...............OOBBBBBBSSBBBBBOO...............",
	"..............OOBBBBBBBBBBBBBBBBOO..............",
	".............OOBBBBBBBBBBBBBBBBBBOO.............",
	"............OOHHHHHHHHLLHHHHHHHHAOO............",
	"...........OOHLLHHHHHHHHHHHHHHHHAAAH..........",
	"..........OOHHHHHHLLHHHHHHHHHHHHAAHHHH........",
	".........OOHHHHHLLHHHHHHHHHHHHHHHAAHHH........",
	"........OOHHHLLHHHHHHHHHHHHHHHHHHHHHAAH.......",
	".......OOHHHLLHHHHHBBHHHHHHBBHHHHHHHHHHO......",
	".......OOHHLBOOBBBBBBBBBBBBBBBBBOOBBLHHO......",
	".......OOHHLBBEEEEEEBBBBBBBBEEEEEEBBLHHO......",
	".......OOHHLBBEEPPPEBBBBBBBBEPPPEEBBLHHO......",
	".......OOHHLBBEPPPPEBBBBBBBBEPPPPEBBLHHO......",
	".......OOHHLBBEPPPPEBBBBBBBBEPPPPEBBLHHO......",
	".......OOHHLBBEPPPPEBBBBBBBBEPPPPEBBLHHO......",
	".......OOHHLBBEEEEEEBBBBBBBBEEEEEEBBLHHO......",
	".......OOHHLBBBBBBBBBBBBBBBBBBBBBBBBLHHO......",
	".......OOHHLRRRRBBBBBBBBBBBBBBBBRRRRLHHO......",
	".......OOHHLRRRRBBBBBBBBBBBBBBBBRRRRLHHO......",
	".......OOHLBBBBBBBBBBBMBBBMBBBBBBBBBBLHO......",
	".......OOHLBBBBBBBBBBBBMMMBBBBBBBBBBBLHO......",
	".......OODBBBBBBBBBBBBBBBBBBBBBBBBBBBBDO......",
	".......OOFBBBBBBBBBBBBBBBBBBBBBBBBBBBBFO......",
	"......OODBBBBBBBBBVVVVVVVVVVBBBBBBBBBDOO......",
	"......OODBBBBBBBBVVVVVVVVVVVVBBBBBBBBDOO......",
	".......ODFBBBBBBVVVVVVVVVVVVVVBBBBBBFDO.......",
	".......ODFFBBBBBVVVVVVVVVVVVVVBBBBBFFDO.......",
	".......ODFFBBBBBVVVVVVVVVVVVVVBBBBBFFDO.......",
	".......ODBBBBBBBVVVVVVVVVVVVVVBBBBBBBDO.......",
	".......ODBBBBBBVVVVVVVVVVVVVVBBBBBBBDO........",
	".......OODBBBBBBVVVVVVVVVVVVBBBBBBBDOO........",
	"........OODBBBBBBVVVVVVVVVVBBBBBBBDOO.........",
	".........OODBBBBBVVVVVVVVVVBBBBBBDOO..........",
	"...........ODBBBVDDVVVVVVVDBBBBDOO............",
	".........OOTTTT..OODBBBVDBBBDOO...............",
	"......ODTTTTTT....OODBBBVBBDOO................",
	"....ODTTT.TTTDO.....OODBVBBDOO................",
	".....OD....DTO.......OOBBBBOO.................",
	"......OO....OO.........OOOO...................",
	"..............................................",
	"..............................................",
}

func main() {
	w := 0
	for _, row := range art {
		if len(row) > w {
			w = len(row)
		}
	}
	for i, row := range art {
		for x, ch := range row {
			if _, ok := palette[ch]; !ok {
				fmt.Fprintf(os.Stderr, "row %d col %d: unknown rune %q\n", i, x, ch)
				os.Exit(1)
			}
		}
	}
	h := len(art)
	img := image.NewRGBA(image.Rect(0, 0, w*scale, h*scale))
	for y, row := range art {
		off := (w - len(row) + 1) / 2 // center-pad short rows
		for x, ch := range row {
			c := palette[ch]
			x += off
			for dy := 0; dy < scale; dy++ {
				for dx := 0; dx < scale; dx++ {
					img.SetRGBA(x*scale+dx, y*scale+dy, c)
				}
			}
		}
	}
	f, err := os.Create("assets/kit-chan.png")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("wrote assets/kit-chan.png (%dx%d)\n", w*scale, h*scale)
}
