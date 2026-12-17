package workflow

import (
	"os"

	"github.com/google/uuid"
)

func openFile(path string) (*os.File, error) { return os.Open(path) }

func mustUUID(s string) uuid.UUID {
	u, err := uuid.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

func mustUUIDPtr(s string) *uuid.UUID {
	u := mustUUID(s)
	return &u
}
