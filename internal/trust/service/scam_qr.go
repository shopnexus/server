package service

import (
	"bytes"
	"fmt"
	"image"
	_ "image/jpeg" // processed photos are JPEG

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/multi/qrcode"
)

// readQR returns what the QR codes in a photo say, none for a photo without
// one. The reader is not written for hostile images, so a panic in it is an
// error here.
func readQR(photo []byte) (codes []string, err error) {
	defer func() {
		if p := recover(); p != nil {
			codes, err = nil, fmt.Errorf("read the QR codes: %v", p)
		}
	}()
	img, _, err := image.Decode(bytes.NewReader(photo))
	if err != nil {
		return nil, fmt.Errorf("decode the photo: %w", err)
	}
	bits, err := gozxing.NewBinaryBitmapFromImage(img)
	if err != nil {
		return nil, fmt.Errorf("prepare the photo: %w", err)
	}
	found, err := qrcode.NewQRCodeMultiReader().DecodeMultiple(bits, map[gozxing.DecodeHintType]any{gozxing.DecodeHintType_TRY_HARDER: true})
	if err != nil {
		// The reader's error says that the photo holds no code.
		return nil, nil
	}
	for _, r := range found {
		codes = append(codes, r.GetText())
	}
	return codes, nil
}
