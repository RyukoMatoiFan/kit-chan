//go:build windows && !selftest

package main

func maybeRunSelfTest(c *chatWindow) {}

func selfTestAutoSavePath() string { return "" }
