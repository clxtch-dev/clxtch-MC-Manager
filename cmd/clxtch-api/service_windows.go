// Copyright (c) 2026 clxtch.dev
package main

import (
	"context"
	"log"
	"os"
	"time"

	"golang.org/x/sys/windows/svc"
)

const serviceName = "ClxtchMCManager"

func runAsService() (bool, error) {
	active, err := svc.IsWindowsService()
	if err != nil || !active {
		return active, err
	}
	return true, svc.Run(serviceName, panelService{})
}

type panelService struct{}

func (panelService) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending, WaitHint: 10000}
	if path := os.Getenv("CLXTCH_SERVICE_LOG"); path != "" {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return true, 1
		}
		defer file.Close()
		log.SetOutput(file)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runContext(ctx) }()
	current := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	status <- current
	var deadline <-chan time.Time
	for {
		select {
		case err := <-done:
			if err != nil {
				log.Print(err)
				return true, 1
			}
			return false, 0
		case <-deadline:
			return true, 2
		case event, ok := <-requests:
			if !ok {
				requests = nil
				cancel()
				deadline = time.After(20 * time.Second)
				continue
			}
			switch event.Cmd {
			case svc.Interrogate:
				status <- current
			case svc.Stop, svc.Shutdown:
				if deadline == nil {
					current = svc.Status{State: svc.StopPending, WaitHint: 20000}
					status <- current
					cancel()
					deadline = time.After(20 * time.Second)
				}
			}
		}
	}
}
