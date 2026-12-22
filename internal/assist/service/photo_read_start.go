package service

import (
	"context"
	"uuid"
)

// StartPhotoRead is UC-LST-01, step 2: a key the account started a read
// with already answers that read; otherwise it keeps the seller's note
// under the account and the key, runs PhotoRead.Start, then reads the read
// it started. Without a note the read has the photo alone.
func (a *Assist) StartPhotoRead(ctx context.Context, account, key, photo uuid.UUID, note string) (ListingReadView, error) {
	return startWithWords(ctx, a, a.startPhoto, account, key, note, StartPhotoInput{Account: account, Key: key, Photo: photo})
}
