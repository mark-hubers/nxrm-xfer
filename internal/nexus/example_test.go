package nexus_test

import (
	"fmt"

	"github.com/mark-hubers/nxrm-xfer/internal/nexus"
)

// Paths arrive from every direction - typed by a person, walked on Windows,
// read back from the API - and all of them must reach the server in the one
// form Nexus stores: a single leading slash, forward separators, no doubled
// slashes anywhere.
func ExampleNormaliseAssetPath() {
	fmt.Println(nexus.NormaliseAssetPath("team/tools/file.jar"))
	fmt.Println(nexus.NormaliseAssetPath(`team\tools\file.jar`))
	fmt.Println(nexus.NormaliseAssetPath("//team//tools/file.jar"))
	// Output:
	// /team/tools/file.jar
	// /team/tools/file.jar
	// /team/tools/file.jar
}
