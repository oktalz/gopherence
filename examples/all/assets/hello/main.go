package main

import (
	"fmt"
	"runtime"
)

func main() {
	fmt.Println("Hello from a slide!")
	fmt.Println("Go", runtime.Version())
	fmt.Println("on", runtime.GOOS+"/"+runtime.GOARCH)
}
