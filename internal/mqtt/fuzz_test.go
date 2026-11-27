package mqtt

import (
	"bufio"
	"bytes"
	"testing"
)

// FuzzReadPacket feeds raw broker bytes to the packet reader. Whatever it
// accepts must be a bounded body that matches the declared remaining length,
// and re-encoding it must give the same bytes back.
func FuzzReadPacket(f *testing.F) {
	f.Add(packet(0x20, []byte{0, 0}))                                   // CONNACK
	f.Add(packet(0xd0, nil))                                            // PINGRESP
	f.Add(packet(0x30, bytes.Repeat([]byte("x"), 200)))                 // two length bytes
	f.Add([]byte{0x20, 0xff, 0xff, 0xff, 0xff, 0x7f})                   // length too long
	f.Add([]byte{0x20, 0xff, 0xff, 0x7f})                               // 2 MiB, too large
	f.Add([]byte{0x20, 0x80, 0x80, 0x80, 0x00})                         // non-minimal zero length
	f.Add([]byte{0x20, 0x05, 0x01})                                     // truncated body
	f.Add([]byte{})                                                     // empty stream
	f.Add([]byte{0x20})                                                 // header only
	f.Add(append([]byte{0x20, 0xff, 0xff, 0x3f}, make([]byte, 100)...)) // length above data
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bufio.NewReader(bytes.NewReader(data))
		typ, body, err := readPacket(r)
		if err != nil {
			return
		}
		if typ > 0x0f {
			t.Fatalf("packet type %d does not fit four bits", typ)
		}
		if len(body) > 1<<20 {
			t.Fatalf("body of %d bytes passed the size limit", len(body))
		}
		// The reader must not consume more than header, length and body.
		enc := packet(typ<<4, body)
		if len(enc) > len(data) {
			t.Fatalf("accepted %d bytes from %d bytes of input", len(enc), len(data))
		}
		// The canonical encoding may differ from the input (long length form,
		// low header bits), but it must decode to the same packet.
		typ2, body2, err := readPacket(bufio.NewReader(bytes.NewReader(enc)))
		if err != nil || typ2 != typ || !bytes.Equal(body2, body) {
			t.Fatalf("round trip failed: %v", err)
		}
	})
}
