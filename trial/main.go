//go:build linux

// The trial prints what was counted since the last line it read.
package main

import (
	"bufio"
	"fmt"
	"net/netip"
	"os"
	"time"

	"github.com/Disdemon/Slipway/internal/links"
)

func main() {
	c, err := links.NewCounter(netip.MustParsePrefix("10.240.0.0/12"))
	if err != nil {
		fmt.Println("NO COUNTER:", err)
		os.Exit(1)
	}
	defer c.Close()
	fmt.Println("counting")
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		start := time.Now()
		m, err := c.Take()
		fmt.Println("==", in.Text(), "read in", time.Since(start), err)
		for p, n := range m {
			fmt.Println("  ", p.From, ">", p.To, n.Bytes, "bytes", n.Opened, "opened")
		}
	}
}
