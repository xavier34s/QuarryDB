.PHONY: build clean

DIST := dist

build:
	mkdir -p $(DIST)
	GOOS=js GOARCH=wasm go build -o $(DIST)/anystore.wasm .
