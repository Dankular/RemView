// remview-fixture converts an Annex B HEVC stream with access unit delimiters (ffmpeg x265 aud=1) into the
// length-prefixed access unit file the host's --input option reads.
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"

	"github.com/Dankular/RemView/runtime/internal/media"
)

func main() {
	data, err := io.ReadAll(bufio.NewReader(os.Stdin))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()
	var starts []int
	for i := 0; i+4 <= len(data); i++ {
		// A new access unit begins at each AUD (NAL type 35) behind a 4-byte start code.
		if bytes.Equal(data[i:i+4], []byte{0, 0, 0, 1}) && i+5 < len(data) && (data[i+4]>>1)&0x3f == 35 {
			starts = append(starts, i)
		}
	}
	for n, s := range starts {
		end := len(data)
		if n+1 < len(starts) {
			end = starts[n+1]
		}
		if err := media.WriteAccessUnit(out, data[s:end]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	fmt.Fprintf(os.Stderr, "%d access units\n", len(starts))
}
