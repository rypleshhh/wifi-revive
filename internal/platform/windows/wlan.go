//go:build windows

package windows

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"github.com/rypleshhh/wifi-revive/internal/core"
	"golang.org/x/sys/windows"
)

var (
	wlanapi                = windows.NewLazySystemDLL("wlanapi.dll")
	procWlanOpenHandle     = wlanapi.NewProc("WlanOpenHandle")
	procWlanCloseHandle    = wlanapi.NewProc("WlanCloseHandle")
	procWlanFreeMemory     = wlanapi.NewProc("WlanFreeMemory")
	procWlanEnumInterfaces = wlanapi.NewProc("WlanEnumInterfaces")
	procWlanQueryInterface = wlanapi.NewProc("WlanQueryInterface")
	procWlanGetProfileList = wlanapi.NewProc("WlanGetProfileList")
	procWlanConnect        = wlanapi.NewProc("WlanConnect")
	procWlanDisconnect     = wlanapi.NewProc("WlanDisconnect")
)

func ensureWlanLoaded() error {
	if err := wlanapi.Load(); err != nil {
		return fmt.Errorf("загрузка wlanapi.dll: %w", err)
	}
	for _, proc := range []*windows.LazyProc{
		procWlanOpenHandle, procWlanCloseHandle, procWlanFreeMemory,
		procWlanEnumInterfaces, procWlanQueryInterface, procWlanGetProfileList,
		procWlanConnect, procWlanDisconnect,
	} {
		if err := proc.Find(); err != nil {
			return fmt.Errorf("поиск %s в wlanapi.dll: %w", proc.Name, err)
		}
	}
	return nil
}

const (
	wlanIntfOpcodeCurrentConnection = 7
	wlanConnectionModeProfile       = 0
	dot11BSSTypeInfrastructure      = 1

	wlanStateConnected      = 1
	wlanStateAssociating    = 5
	wlanStateDiscovering    = 6
	wlanStateAuthenticating = 7
)

type wlanInterfaceInfo struct {
	InterfaceGuid windows.GUID
	Description   [256]uint16
	State         uint32
}

type wlanInterfaceInfoList struct {
	NumberOfItems uint32
	Index         uint32
	InterfaceInfo [1]wlanInterfaceInfo
}

type dot11SSID struct {
	Length uint32
	SSID   [32]byte
}

type wlanAssociationAttributes struct {
	Dot11Ssid     dot11SSID
	Dot11BssType  uint32
	Dot11Bssid    [6]byte
	_             [2]byte
	Dot11PhyType  uint32
	Dot11PhyIndex uint32
	SignalQuality uint32
	RxRate        uint32
	TxRate        uint32
}

type wlanSecurityAttributes struct {
	SecurityEnabled int32
	OneXEnabled     int32
	AuthAlgo        uint32
	CipherAlgo      uint32
}

type wlanConnectionAttributes struct {
	State          uint32
	ConnectionMode uint32
	ProfileName    [256]uint16
	Assoc          wlanAssociationAttributes
	Security       wlanSecurityAttributes
}

type wlanProfileInfo struct {
	ProfileName [256]uint16
	Flags       uint32
}

type wlanProfileInfoList struct {
	NumberOfItems uint32
	Index         uint32
	ProfileInfo   [1]wlanProfileInfo
}

type wlanConnectionParameters struct {
	ConnectionMode   uint32
	Profile          *uint16
	Dot11Ssid        *dot11SSID
	DesiredBssidList unsafe.Pointer
	Dot11BssType     uint32
	Flags            uint32
}

type wlanState struct {
	LinkState core.LinkState
	SSID      string
	BSSID     string
	Signal    int
}

func withWlanInterface(preferredGUID windows.GUID, hasGUID bool, fn func(handle windows.Handle, guid windows.GUID, iface wlanInterfaceInfo, found bool) error) error {
	var negVer uint32
	var handle windows.Handle
	if r1, _, _ := procWlanOpenHandle.Call(2, 0, uintptr(unsafe.Pointer(&negVer)), uintptr(unsafe.Pointer(&handle))); r1 != 0 {
		return fmt.Errorf("WlanOpenHandle: %w", syscall.Errno(r1))
	}
	defer procWlanCloseHandle.Call(uintptr(handle), 0)

	var listPtr *wlanInterfaceInfoList
	if r1, _, _ := procWlanEnumInterfaces.Call(uintptr(handle), 0, uintptr(unsafe.Pointer(&listPtr))); r1 != 0 {
		return fmt.Errorf("WlanEnumInterfaces: %w", syscall.Errno(r1))
	}
	if listPtr == nil {
		return fn(handle, windows.GUID{}, wlanInterfaceInfo{}, false)
	}
	defer procWlanFreeMemory.Call(uintptr(unsafe.Pointer(listPtr)))

	if listPtr.NumberOfItems == 0 {
		return fn(handle, windows.GUID{}, wlanInterfaceInfo{}, false)
	}

	base := unsafe.Pointer(&listPtr.InterfaceInfo[0])
	step := unsafe.Sizeof(wlanInterfaceInfo{})
	if hasGUID {
		for i := 0; i < int(listPtr.NumberOfItems); i++ {
			item := *(*wlanInterfaceInfo)(unsafe.Add(base, uintptr(i)*step))
			if item.InterfaceGuid == preferredGUID {
				return fn(handle, item.InterfaceGuid, item, true)
			}
		}
		return fmt.Errorf("Wi-Fi интерфейс с заданным GUID не найден")
	}

	first := *(*wlanInterfaceInfo)(base)
	return fn(handle, first.InterfaceGuid, first, true)
}

func mapWlanState(st uint32) core.LinkState {
	switch st {
	case wlanStateConnected:
		return core.LinkConnected
	case wlanStateAssociating, wlanStateDiscovering, wlanStateAuthenticating:
		return core.LinkConnecting
	default:
		return core.LinkDisconnected
	}
}

func wlanCurrentState(preferredGUID windows.GUID, hasGUID bool) (wlanState, error) {
	var res wlanState
	err := withWlanInterface(preferredGUID, hasGUID, func(handle windows.Handle, guid windows.GUID, iface wlanInterfaceInfo, found bool) error {
		if !found {
			res.LinkState = core.LinkDisconnected
			return nil
		}
		res.LinkState = mapWlanState(iface.State)
		if res.LinkState == core.LinkDisconnected {
			return nil
		}

		var dataSize uint32
		var connPtr *wlanConnectionAttributes
		r1, _, _ := procWlanQueryInterface.Call(
			uintptr(handle), uintptr(unsafe.Pointer(&guid)),
			wlanIntfOpcodeCurrentConnection, 0,
			uintptr(unsafe.Pointer(&dataSize)), uintptr(unsafe.Pointer(&connPtr)), 0,
		)
		if r1 != 0 {
			if syscall.Errno(r1) == windows.ERROR_INVALID_STATE {
				// При associating/authenticating WlanQueryInterface штатно отдаёт ERROR_INVALID_STATE — не затираем LinkConnecting.
				if res.LinkState == core.LinkConnected {
					res.LinkState = core.LinkDisconnected
				}
				return nil
			}
			return fmt.Errorf("WlanQueryInterface: %w", syscall.Errno(r1))
		}
		if connPtr == nil {
			return nil
		}
		defer procWlanFreeMemory.Call(uintptr(unsafe.Pointer(connPtr)))

		res.LinkState = mapWlanState(connPtr.State)
		if n := int(connPtr.Assoc.Dot11Ssid.Length); n > 0 && n <= len(connPtr.Assoc.Dot11Ssid.SSID) {
			res.SSID = string(connPtr.Assoc.Dot11Ssid.SSID[:n])
		} else {
			res.SSID = windows.UTF16ToString(connPtr.ProfileName[:])
		}
		if b := connPtr.Assoc.Dot11Bssid; b != [6]byte{} {
			res.BSSID = fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", b[0], b[1], b[2], b[3], b[4], b[5])
		}
		res.Signal = int(connPtr.Assoc.SignalQuality)
		return nil
	})
	return res, err
}

func wlanListProfiles(preferredGUID windows.GUID, hasGUID bool) ([]string, error) {
	var profiles []string
	err := withWlanInterface(preferredGUID, hasGUID, func(handle windows.Handle, guid windows.GUID, _ wlanInterfaceInfo, found bool) error {
		if !found {
			return nil
		}
		var listPtr *wlanProfileInfoList
		if r1, _, _ := procWlanGetProfileList.Call(uintptr(handle), uintptr(unsafe.Pointer(&guid)), 0, uintptr(unsafe.Pointer(&listPtr))); r1 != 0 {
			return fmt.Errorf("WlanGetProfileList: %w", syscall.Errno(r1))
		}
		if listPtr == nil {
			return nil
		}
		defer procWlanFreeMemory.Call(uintptr(unsafe.Pointer(listPtr)))

		base := unsafe.Pointer(&listPtr.ProfileInfo[0])
		step := unsafe.Sizeof(wlanProfileInfo{})
		profiles = make([]string, 0, listPtr.NumberOfItems)
		for i := 0; i < int(listPtr.NumberOfItems); i++ {
			item := *(*wlanProfileInfo)(unsafe.Add(base, uintptr(i)*step))
			if name := strings.TrimSpace(windows.UTF16ToString(item.ProfileName[:])); name != "" {
				profiles = append(profiles, name)
			}
		}
		return nil
	})
	return profiles, err
}

func wlanConnect(ssid string, preferredGUID windows.GUID, hasGUID bool) error {
	profPtr, err := windows.UTF16PtrFromString(ssid)
	if err != nil {
		return fmt.Errorf("кодирование профиля %q: %w", ssid, err)
	}
	return withWlanInterface(preferredGUID, hasGUID, func(handle windows.Handle, guid windows.GUID, _ wlanInterfaceInfo, found bool) error {
		if !found {
			return fmt.Errorf("Wi-Fi интерфейс не найден")
		}
		params := wlanConnectionParameters{
			ConnectionMode: wlanConnectionModeProfile,
			Profile:        profPtr,
			Dot11BssType:   dot11BSSTypeInfrastructure,
		}
		if r1, _, _ := procWlanConnect.Call(uintptr(handle), uintptr(unsafe.Pointer(&guid)), uintptr(unsafe.Pointer(&params)), 0); r1 != 0 {
			return fmt.Errorf("WlanConnect %q: %w", ssid, syscall.Errno(r1))
		}
		return nil
	})
}

func wlanDisconnect(preferredGUID windows.GUID, hasGUID bool) error {
	return withWlanInterface(preferredGUID, hasGUID, func(handle windows.Handle, guid windows.GUID, _ wlanInterfaceInfo, found bool) error {
		if !found {
			return nil
		}
		if r1, _, _ := procWlanDisconnect.Call(uintptr(handle), uintptr(unsafe.Pointer(&guid)), 0); r1 != 0 {
			return fmt.Errorf("WlanDisconnect: %w", syscall.Errno(r1))
		}
		return nil
	})
}
