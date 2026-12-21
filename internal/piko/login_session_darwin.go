package piko

import (
	"errors"
	"os"
	"os/user"
	"strconv"
)

func ownUserUnknown() bool {
	_, err := user.LookupId(strconv.Itoa(os.Getuid()))
	var unknown user.UnknownUserIdError
	return errors.As(err, &unknown)
}
