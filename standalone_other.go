//go:build !linux

package main

import "errors"

func standalone() error {
	return errors.New("单容器模式仅适用于 AiSSH Linux Docker 镜像")
}
