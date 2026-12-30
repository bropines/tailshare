package main

import ts "github.com/bropines/tailshare"

func configure(*ts.Config, string) {}
func track(ts.Event)               {}
func blockSize() int64             { return 0 }
