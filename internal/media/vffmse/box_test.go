package vffmse

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func boxBytes(typ string, payload []byte) []byte {
	size := 8 + len(payload)
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(size))
	out := append(b, []byte(typ)...)
	out = append(out, payload...)
	return out
}

func TestScanTopBoxes(t *testing.T) {
	data := append(boxBytes("ftyp", []byte("iso5")), boxBytes("moov", []byte("mvhd"))...)
	data = append(data, boxBytes("moof", []byte("mfhd"))...)
	data = append(data, boxBytes("mdat", make([]byte, 10))...)
	data = append(data, boxBytes("mfra", []byte("mfro"))...)

	boxes := scanTopBoxes(data)
	want := []string{"ftyp", "moov", "moof", "mdat", "mfra"}
	if len(boxes) != len(want) {
		t.Fatalf("boxes=%v, want %v", boxes, want)
	}
	for i, w := range want {
		if boxes[i].typ != w {
			t.Fatalf("box[%d]=%s, want %s", i, boxes[i].typ, w)
		}
	}
}

func TestCollectInitAndFrag(t *testing.T) {
	data := append(boxBytes("ftyp", []byte("iso5")), boxBytes("moov", []byte("mvhd"))...)
	data = append(data, boxBytes("moof", []byte("mfhd"))...)
	data = append(data, boxBytes("mdat", make([]byte, 10))...)
	data = append(data, boxBytes("mfra", []byte("mfro"))...)

	init := collectBoxes(data, "ftyp", "moov")
	if !bytes.Contains(init, []byte("iso5")) || !bytes.Contains(init, []byte("mvhd")) {
		t.Fatal("init must contain ftyp+moov payloads")
	}
	if bytes.Contains(init, []byte("moof")) || bytes.Contains(init, []byte("mdat")) {
		t.Fatal("init must not contain frag boxes")
	}

	frag := collectBoxes(data, "moof", "mdat")
	if !bytes.Contains(frag, []byte("mfhd")) || len(frag) < 8+10 {
		t.Fatal("frag must contain moof+mdat payloads")
	}
	if bytes.Contains(frag, []byte("ftyp")) || bytes.Contains(frag, []byte("moov")) || bytes.Contains(frag, []byte("mfro")) {
		t.Fatal("frag must not repeat ftyp/moov/mfra")
	}
}
