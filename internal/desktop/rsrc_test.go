package desktop

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestResourceObjectArchitectureAndLayout(t *testing.T) {
	for _, tc := range []struct {
		arch    string
		machine uint16
		reloc   uint16
	}{{"amd64", machineAMD64, relAMD64Addr}, {"arm64", machineARM64, relARM64Addr}} {
		t.Run(tc.arch, func(t *testing.T) {
			obj, err := ResourceObject(tc.arch)
			if err != nil {
				t.Fatal(err)
			}
			if got := binary.LittleEndian.Uint16(obj); got != tc.machine {
				t.Fatalf("machine = %#x, want %#x", got, tc.machine)
			}
			if got := binary.LittleEndian.Uint16(obj[coffHeaderLen+32:]); got != uint16(len(exeIconSizes)+1) {
				t.Fatalf("relocation count = %d", got)
			}
			relOff := int(binary.LittleEndian.Uint32(obj[coffHeaderLen+24:]))
			for i := 0; i < len(exeIconSizes)+1; i++ {
				if got := binary.LittleEndian.Uint16(obj[relOff+i*10+8:]); got != tc.reloc {
					t.Fatalf("relocation %d type = %#x, want %#x", i, got, tc.reloc)
				}
			}
		})
	}
	if _, err := ResourceObject("386"); err == nil {
		t.Fatal("unsupported architecture succeeded")
	}
}

func TestIconImageUsesDIBAndPNGEncodings(t *testing.T) {
	dib, err := iconImage(32)
	if err != nil {
		t.Fatal(err)
	}
	if len(dib) <= 40 || binary.LittleEndian.Uint32(dib) != 40 || int32(binary.LittleEndian.Uint32(dib[4:])) != 32 {
		t.Fatalf("invalid 32px DIB header: %x", dib[:min(len(dib), 40)])
	}
	img, err := iconImage(256)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(img))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Bounds().Dx() != 256 || decoded.Bounds().Dy() != 256 {
		t.Fatalf("PNG bounds = %v", decoded.Bounds())
	}
}

func TestResourceSectionRecordsImagesAndGroupIcon(t *testing.T) {
	images := [][]byte{{1, 2}, {3, 4, 5}}
	section, relocs := resourceSection(images)
	if len(relocs) != len(images)+1 {
		t.Fatalf("relocations = %d, want %d", len(relocs), len(images)+1)
	}
	for i, off := range relocs {
		if off < 0 || off+16 > len(section) {
			t.Fatalf("relocation %d outside section: %d", i, off)
		}
	}
	group := groupIcon(images)
	if got := binary.LittleEndian.Uint16(group[4:]); got != uint16(len(images)) {
		t.Fatalf("group image count = %d", got)
	}
	if !bytes.Contains(section, images[0]) || !bytes.Contains(section, images[1]) || !bytes.Contains(section, group) {
		t.Fatal("section omits an icon image or group icon")
	}
}
