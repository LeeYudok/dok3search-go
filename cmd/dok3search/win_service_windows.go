//go:build windows

package main

import (
	"context"
	"fmt"
	"sync"
	"syscall"
	"unsafe"
)

const (
	serviceWin32OwnProcess = 0x00000010
	serviceStateStopped    = 1
	serviceStateStartPend  = 2
	serviceStateStopPend   = 3
	serviceStateRunning    = 4
	serviceAcceptStop      = 0x00000001
	serviceAcceptShutdown  = 0x00000004
	serviceControlStop     = 1
	serviceControlInterr   = 4
	serviceControlShutdown = 5
	noError                = 0
	errorCallNotImpl       = 120
)

type winServiceStatus struct {
	ServiceType             uint32
	CurrentState            uint32
	ControlsAccepted        uint32
	Win32ExitCode           uint32
	ServiceSpecificExitCode uint32
	CheckPoint              uint32
	WaitHint                uint32
}

type winServiceTableEntry struct {
	ServiceName *uint16
	ServiceProc uintptr
}

var (
	advapi32                    = syscall.NewLazyDLL("advapi32.dll")
	procStartServiceCtrlDispW   = advapi32.NewProc("StartServiceCtrlDispatcherW")
	procRegisterServiceCtrlHdlW = advapi32.NewProc("RegisterServiceCtrlHandlerExW")
	procSetServiceStatus        = advapi32.NewProc("SetServiceStatus")

	svcCfgMu sync.Mutex
	svcCfg   ServerConfig
)

func runWindowsService(cfg ServerConfig) error {
	svcCfgMu.Lock()
	svcCfg = cfg
	svcCfgMu.Unlock()

	namePtr, err := syscall.UTF16PtrFromString(windowsServiceName)
	if err != nil {
		return err
	}
	table := [2]winServiceTableEntry{
		{
			ServiceName: namePtr,
			ServiceProc: syscall.NewCallback(winServiceMain),
		},
		{},
	}
	r1, _, callErr := procStartServiceCtrlDispW.Call(uintptr(unsafe.Pointer(&table[0])))
	if r1 == 0 {
		return fmt.Errorf("StartServiceCtrlDispatcherW failed: %w", callErr)
	}
	return nil
}

func winServiceMain(_ uint32, _ **uint16) uintptr {
	svcCfgMu.Lock()
	cfg := svcCfg
	svcCfgMu.Unlock()

	cfg.Log = serviceLogConfig(cfg)
	defer startLogFile(cfg.Log)()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	namePtr, _ := syscall.UTF16PtrFromString(windowsServiceName)
	handler := syscall.NewCallback(func(ctrl uint32, _ uint32, _ uintptr, _ uintptr) uintptr {
		switch ctrl {
		case serviceControlInterr:
			return noError
		case serviceControlStop, serviceControlShutdown:
			cancel()
			return noError
		default:
			return errorCallNotImpl
		}
	})

	handle, _, _ := procRegisterServiceCtrlHdlW.Call(uintptr(unsafe.Pointer(namePtr)), handler, 0)
	if handle == 0 {
		return 0
	}

	report := func(state ServiceLifecycleState, ok bool) {
		var st winServiceStatus
		st.ServiceType = serviceWin32OwnProcess
		switch state {
		case ServiceStartPending:
			st.CurrentState = serviceStateStartPend
			st.CheckPoint = 1
			st.WaitHint = 30000
		case ServiceRunning:
			st.CurrentState = serviceStateRunning
			st.ControlsAccepted = serviceAcceptStop | serviceAcceptShutdown
		case ServiceStopPending:
			st.CurrentState = serviceStateStopPend
			st.CheckPoint = 1
			st.WaitHint = 30000
		case ServiceStopped:
			st.CurrentState = serviceStateStopped
			if !ok {
				st.Win32ExitCode = 1
			}
		}
		_, _, _ = procSetServiceStatus.Call(handle, uintptr(unsafe.Pointer(&st)))
	}

	_ = RunServiceLifecycle(ctx, report, func(c context.Context, onReady func()) error {
		err := runServer(c, cfg, func(_ string) { onReady() })
		if err != nil {
			logOnly("ERROR", "dok3search server error: %v", err)
		}
		return err
	})
	return 0
}
