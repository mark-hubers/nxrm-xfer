package main

import (
	"os"
	"regexp"
	"testing"
)

// The golang image sets GOTOOLCHAIN=local, so the toolchain line in go.mod
// does not reach a build inside it. The Dockerfile named golang:1.25 while
// go.mod said go1.27.5, and the image shipped a binary built with go1.25.14.
// Nothing failed. This fails when the two files name different versions.
func TestDockerfileBuildsWithTheToolchainInGoMod(t *testing.T) {
	const root = "../../"
	gomod, err := os.ReadFile(root + "go.mod")
	if err != nil {
		t.Fatal(err)
	}
	dockerfile, err := os.ReadFile(root + "Dockerfile")
	if err != nil {
		t.Fatal(err)
	}

	toolchain := regexp.MustCompile(`(?m)^toolchain go(\S+)`).FindSubmatch(gomod)
	if toolchain == nil {
		t.Fatal("go.mod has no toolchain line to compare against")
	}
	image := regexp.MustCompile(`(?m)^FROM golang:(\S+)`).FindSubmatch(dockerfile)
	if image == nil {
		t.Fatal("the Dockerfile has no FROM golang: line to compare")
	}
	if string(image[1]) != string(toolchain[1]) {
		t.Errorf("the Dockerfile builds with golang:%s but go.mod says toolchain go%s; change the two together",
			image[1], toolchain[1])
	}
}
