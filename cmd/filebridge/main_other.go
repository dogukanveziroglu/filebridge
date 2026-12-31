//go:build !darwin

package main

func isPackage(string) bool { return false } // only macOS has folders that are more
