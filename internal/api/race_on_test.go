//go:build race

package api

// raceOn: built with -race (tests that walk every route ask fewer values).
const raceOn = true
