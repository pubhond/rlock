// Package ec2scripts holds what rlock installs on the machines that batches run on.
package ec2scripts

import _ "embed"

//go:embed worker.py
var Worker string

//go:embed bootstrap.sh
var Bootstrap string

//go:embed tools.sh
var Tools string

//go:embed gremlins/watch.py
var Watch string
