//go:build !unix

package main

// assure runs no campaign where there are no process groups.
func ended(int) bool { return true }
