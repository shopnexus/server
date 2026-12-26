package domain

import catalogdomain "github.com/shopnexus/server/internal/catalog/domain"

// FusePhoto is the weights of a photo search; Reading.Fuse gives a query's.
// Similar listings rank in catalog, by catalogdomain.FuseSimilar.
var FusePhoto = catalogdomain.Weights{Photo: 1}
