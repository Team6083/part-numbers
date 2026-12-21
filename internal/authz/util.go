package authz

import (
	"errors"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

func isNoDocs(err error) bool { return errors.Is(err, mongo.ErrNoDocuments) }
