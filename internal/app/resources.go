package app

import (
	"errors"
	"fmt"
	"log/slog"
)

type resource struct {
	name  string
	close func() error
}

type resources struct {
	logger *slog.Logger
	items  []resource
}

func (r *resources) add(name string, closeResource func() error) {
	r.items = append(r.items, resource{name: name, close: closeResource})
}

func (r *resources) close(cause error) error {
	for index := len(r.items) - 1; index >= 0; index-- {
		item := r.items[index]
		if err := item.close(); err != nil {
			cause = errors.Join(cause, fmt.Errorf("close %s: %w", item.name, err))
			r.logger.Error("resource close failed", "resource", item.name, "error", err)
			continue
		}
		r.logger.Info("resource closed", "resource", item.name)
	}
	return cause
}
