//go:build !linux

package main

func runAsDataOwner(string) error { return nil }
