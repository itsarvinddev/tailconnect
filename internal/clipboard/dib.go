package clipboard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
)

const (
	dibInfoHeaderSize       = 40
	dibBitfieldsMaskSize    = 12
	dibCompressionRGB       = 0
	dibCompressionBitfields = 3
	dibMaskRed              = 0x00ff0000
	dibMaskGreen            = 0x0000ff00
	dibMaskBlue             = 0x000000ff
)

func decodeDIB(data []byte) ([]byte, error) {
	if len(data) < dibInfoHeaderSize {
		return nil, errors.New("truncated clipboard bitmap")
	}
	header := int(uint32LE(data, 0))
	w, h := int64(int32(uint32LE(data, 4))), int64(int32(uint32LE(data, 8)))
	bits := int(binary.LittleEndian.Uint16(data[14:16]))
	compression := uint32LE(data, 16)
	if header < dibInfoHeaderSize || header > len(data) || w <= 0 || h == 0 || w > maxClipboardImageDim || h < -maxClipboardImageDim || h > maxClipboardImageDim || (bits != 24 && bits != 32) {
		return nil, errors.New("unsupported clipboard bitmap")
	}
	topDown := h < 0
	if topDown {
		h = -h
	}
	if w*h > maxClipboardImagePixels {
		return nil, ErrPayloadTooLarge
	}
	if compression != dibCompressionRGB && compression != dibCompressionBitfields {
		return nil, errors.New("compressed clipboard bitmap unsupported")
	}
	if compression == dibCompressionBitfields {
		if len(data) < dibInfoHeaderSize+dibBitfieldsMaskSize ||
			uint32LE(data, dibInfoHeaderSize) != dibMaskRed ||
			uint32LE(data, dibInfoHeaderSize+4) != dibMaskGreen ||
			uint32LE(data, dibInfoHeaderSize+8) != dibMaskBlue {
			return nil, errors.New("unsupported clipboard bitmap channel masks")
		}
		if header == dibInfoHeaderSize {
			header += dibBitfieldsMaskSize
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
			// In Win32 CF_DIB BI_RGB 32-bit bitmaps, the fourth byte is reserved padding (often 0) rather than alpha, so force opaque alpha.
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

func compositeOverWhite(channel, alpha uint8) uint8 {
	a := uint32(alpha)
	return uint8((uint32(channel)*a + 255*(255-a)) / 255)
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
	if int64(w)*int64(h) > maxClipboardImagePixels {
		return nil, ErrPayloadTooLarge
	}
	topDownHeight := uint32(-int32(h))
	out := make([]byte, dibInfoHeaderSize+w*h*4)
	binary.LittleEndian.PutUint32(out, dibInfoHeaderSize)
	binary.LittleEndian.PutUint32(out[4:], uint32(w))
	binary.LittleEndian.PutUint32(out[8:], topDownHeight)
	binary.LittleEndian.PutUint16(out[12:], 1)
	binary.LittleEndian.PutUint16(out[14:], 32)
	binary.LittleEndian.PutUint32(out[20:], uint32(w*h*4))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBAModel.Convert(img.At(r.Min.X+x, r.Min.Y+y)).(color.NRGBA)
			i := dibInfoHeaderSize + (y*w+x)*4
			// Win32 CF_DIB BI_RGB has no alpha channel, so composite transparency onto white while the companion PNG format preserves alpha.
			out[i] = compositeOverWhite(c.B, c.A)
			out[i+1] = compositeOverWhite(c.G, c.A)
			out[i+2] = compositeOverWhite(c.R, c.A)
		}
	}
	return out, nil
}
