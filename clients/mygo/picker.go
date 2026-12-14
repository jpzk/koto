package main

import "errors"

var errTooBig = errors.New("larger than 10 MiB")

var errReadFailed = errors.New("could not read the file")
