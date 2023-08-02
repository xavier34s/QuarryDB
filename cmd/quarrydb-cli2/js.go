package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/robertkrimen/otto"
)

//go:embed commands.js
var commandsJS string

func newJs() (*js, error) {
	res := &js{
		otto: otto.New(),
	}
	if err := res.init(); err != nil {
		return nil, err
	}
	return res, nil
}

type js struct {
	otto *otto.Otto
}

func (j *js) init() (err error) {
	_, err = j.otto.Run(commandsJS)
	return
}
