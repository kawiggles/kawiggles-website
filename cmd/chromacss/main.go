package main

import (
	"log"
	"os"

	chromahtml "github.com/alecthomas/chroma/v3/formatters/html"
	"github.com/alecthomas/chroma/v3/styles"
)

func main() {
	style := styles.Get("modus-operandi")
	f := chromahtml.New(chromahtml.WithClasses(true))

	err := f.WriteCSS(os.Stdout, style)
	if err != nil {
		log.Fatal(err)
	}
}
