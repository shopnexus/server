package service

import (
	"context"
	"uuid"
)

// StartVideoRead is UC-LST-01, step 2: a key the account started a read
// with already answers that read; otherwise it keeps the phone's
// transcript under the account and the key, runs VideoRead.Start, then
// reads the read it started. Without a transcript the read hears the
// video's sound. The same key sent by two accounts starts two reads.
func (a *Assist) StartVideoRead(ctx context.Context, account, key, video uuid.UUID, transcript string) (ListingReadView, error) {
	return startWithWords(ctx, a, a.startVideo, account, key, transcript, StartInput{Account: account, Video: video, Key: key})
}
