package actors

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPackageSync_NewFailure_IsToldOnce(t *testing.T) {
	a := &PackageSync{}
	missing := errors.New("package acme: object not found")

	assert.Empty(t, a.newFailure(nil))
	assert.Equal(t, missing.Error(), a.newFailure(missing))
	assert.Empty(t, a.newFailure(missing), "the same failure again")
	assert.Equal(t, "database is down", a.newFailure(errors.New("database is down")))
	assert.Empty(t, a.newFailure(nil))
	assert.Equal(t, missing.Error(), a.newFailure(missing), "it failed again after it worked")
}
