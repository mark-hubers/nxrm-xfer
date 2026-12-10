package xfer_test

import (
	"fmt"

	"github.com/mark-hubers/nxrm-xfer/internal/xfer"
)

// AssetPathFor decides where a local file lands in the repository: the
// repo path prefix, then the file's position relative to the local root.
// A file OUTSIDE the root is refused rather than mapped somewhere nobody
// asked for.
func ExampleAssetPathFor() {
	dir, name, _ := xfer.AssetPathFor("team/tools", "/src", "/src/sub/file.jar")
	fmt.Println(dir, name)

	_, _, err := xfer.AssetPathFor("team/tools", "/src", "/elsewhere/file.jar")
	fmt.Println(err)
	// Output:
	// team/tools/sub file.jar
	// /elsewhere/file.jar is outside /src
}
