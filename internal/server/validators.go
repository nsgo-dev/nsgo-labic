package server

import "regexp"

var machineNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)

var labelPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}$`)

var networkNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]{0,127}$`)
