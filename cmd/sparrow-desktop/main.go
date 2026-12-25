package main

import (
	"context"
	"log"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/views/shell"
	"github.com/sparrow-agent/sparrow/core/shellenv"
)

func main() {
	envRes := shellenv.Apply(context.Background(), shellenv.ProbeOptions{})
	if envRes.Warning != "" {
		log.Printf("shellenv warning: %s", envRes.Warning)
	}

	mygo.App.WhenReady(func() {
		mygo.NewWindow(mygo.WindowOptions{
			Title:   "Sparrow (Stage 0)",
			Width:   960,
			Height:  640,
			Content: ui.View(shell.View(envRes)),
		})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
