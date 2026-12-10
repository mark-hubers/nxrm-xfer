package human_test

import (
	"fmt"

	"github.com/mark-hubers/nxrm-xfer/internal/human"
)

// Precision shrinks as the number grows, which is how people read sizes:
// two decimals are worth having on 5 MB and pure noise on 500 MB.
func ExampleSize() {
	fmt.Println(human.Size(48))
	fmt.Println(human.Size(6_000_000))
	fmt.Println(human.Size(4 << 30))
	// Output:
	// 48 B
	// 5.72 MB
	// 4.00 GB
}
