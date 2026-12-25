package actors

import (
	"errors"
	"fmt"
	"time"

	"github.com/open-source-cloud/fuse/internal/contract"
	"github.com/open-source-cloud/fuse/internal/datamodel"
)

// contractRetryDelays are the waits between the attempts to read the data model of a contract. They
// hold only the actor of this workflow, and get over a short failure of the storage.
var contractRetryDelays = []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second}

// checkContract runs a check of data against a contract, again when the data model could not be read.
// The error tells data that does not fit from data that could not be checked.
func checkContract(data, target string, check func() error) error {
	err := check()
	for _, delay := range contractRetryDelays {
		if !errors.Is(err, contract.ErrUnavailable) {
			break
		}
		time.Sleep(delay)
		err = check()
	}
	var problems datamodel.Problems
	switch {
	case err == nil:
		return nil
	case errors.As(err, &problems):
		return fmt.Errorf("%s does not fit %s: %w", data, target, err)
	default:
		return fmt.Errorf("%s could not be checked: %w", data, err)
	}
}
