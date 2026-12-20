package main

import (
	"fmt"
	"strconv"
)

func strconvItoa(n int) string                { return strconv.Itoa(n) }
func fmtSscanf(s string, n *int) (int, error) { return fmt.Sscanf(s, "%d", n) }
