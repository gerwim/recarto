//go:build !linux && !darwin

package graph

import "io/fs"

func statOf(fs.FileInfo) sourceStat { return sourceStat{} }
