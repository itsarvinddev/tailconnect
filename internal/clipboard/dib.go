package clipboard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
)

// decodeDIB supports the uncompressed 24/32-bit bitmap formats commonly placed
// on the Windows clipboard. Unsupported compression fails closed.
func decodeDIB(data []byte) ([]byte, error) {
	if len(data) < 40 {
		return nil, errors.New("truncated clipboard bitmap")
	}
	header := int(uint32LE(data, 0))
	w, h := int64(int32(uint32LE(data, 4))), int64(int32(uint32LE(data, 8)))
	bits := int(binary.LittleEndian.Uint16(data[14:16]))
	compression := uint32LE(data, 16)
	if header < 40 || header > len(data) || w <= 0 || h == 0 || w > 16384 || h < -16384 || h > 16384 || (bits != 24 && bits != 32) {
		return nil, errors.New("unsupported clipboard bitmap")
	}
	topDown := h < 0
	if topDown {
		h = -h
	}
	if w*h > 16*1024*1024 {
		return nil, ErrPayloadTooLarge
	}
	if compression != 0 && compression != 3 {
		return nil, errors.New("compressed clipboard bitmap unsupported")
	}
	if compression == 3 {
		// BITFIELDS is accepted only for conventional Windows BGRA channel masks.
		maskAt := 40
		if len(data) < maskAt+12 || uint32LE(data, maskAt) != 0x00ff0000 || uint32LE(data, maskAt+4) != 0x0000ff00 || uint32LE(data, maskAt+8) != 0x000000ff {
			return nil, errors.New("unsupported clipboard bitmap channel masks")
		}
		if header == 40 {
			header += 12
		}
	}
	stride := ((w*int64(bits) + 31) / 32) * 4
	if int64(header)+stride*h > int64(len(data)) {
		return nil, errors.New("truncated clipboard bitmap pixels")
	}
	img := image.NewNRGBA(image.Rect(0, 0, int(w), int(h)))
	for y := 0; y < int(h); y++ {
		srcY := y
		if !topDown {
			srcY = int(h) - 1 - y
		}
		row := data[header+srcY*int(stride):]
		for x := 0; x < int(w); x++ {
			i := x * (bits / 8)
			// BI_RGB's fourth byte is padding, not a dependable alpha channel.
			img.SetNRGBA(x, y, color.NRGBA{R: row[i+2], G: row[i+1], B: row[i], A: 255})
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	if out.Len() > MaxPlatformBytes {
		return nil, ErrPayloadTooLarge
	}
	return out.Bytes(), nil
}

func encodeDIB(data []byte) ([]byte, error) {
	if err := ValidateItem(Item{MIMEType: "image/png", Data: data}); err != nil {
		return nil, err
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	r := img.Bounds()
	w, h := r.Dx(), r.Dy()
	if int64(w)*int64(h) > 16*1024*1024 {
		return nil, ErrPayloadTooLarge
	}
	// A top-down 32-bit BI_RGB DIB is broadly accepted by native applications.
	out := make([]byte, 40+w*h*4)
	binary.LittleEndian.PutUint32(out, 40)
	binary.LittleEndian.PutUint32(out[4:], uint32(w))
	binary.LittleEndian.PutUint32(out[8:], uint32(-int32(h)))
	binary.LittleEndian.PutUint16(out[12:], 1)
	binary.LittleEndian.PutUint16(out[14:], 32)
	binary.LittleEndian.PutUint32(out[20:], uint32(w*h*4))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBAModel.Convert(img.At(r.Min.X+x, r.Min.Y+y)).(color.NRGBA)
			i := 40 + (y*w+x)*4
			// Composite alpha on white for the legacy CF_DIB representation; the PNG
			// format installed alongside it retains the original transparency.
			a := uint32(c.A)
			out[i] = uint8((uint32(c.B)*a + 255*(255-a)) / 255)
			out[i+1] = uint8((uint32(c.G)*a + 255*(255-a)) / 255)
			out[i+2] = uint8((uint32(c.R)*a + 255*(255-a)) / 255)
		}
	}
	return out, nil
}
