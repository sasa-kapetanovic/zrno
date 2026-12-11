package ops

import (
	"math"
	"time"

	"github.com/godbus/dbus/v5"

	"pocketops/dashboard/box"
)

const (
	sdDest = "org.freedesktop.systemd1"
	sdPath = "/org/freedesktop/systemd1"
)

// services reads the watched units from systemd over D-Bus: one call for
// all of them, then a few properties each.
func services() []Service {
	c, err := box.Bus()
	if err != nil {
		return nil
	}
	// One call for name/description/state of all units. (GetAll on a unit is
	// expensive: ~200 properties, some computed on every read.)
	var units []struct {
		Name, Description, Load, Active, Sub, Following string
		Path                                            dbus.ObjectPath
		JobID                                           uint32
		JobType                                         string
		JobPath                                         dbus.ObjectPath
	}
	if err := c.Object(sdDest, sdPath).Call(sdDest+".Manager.ListUnitsByNames", 0, watchedUnits).Store(&units); err != nil {
		return nil
	}
	var list []Service
	for _, u := range units {
		if u.Load == "not-found" {
			continue
		}
		s := Service{Unit: u.Name, Description: u.Description, Active: u.Active, Sub: u.Sub}
		obj := c.Object(sdDest, u.Path)
		if s.Active == "active" {
			if v, err := obj.GetProperty(sdDest + ".Unit.ActiveEnterTimestamp"); err == nil {
				if ts, _ := v.Value().(uint64); ts > 0 {
					s.Since = time.UnixMicro(int64(ts)).Format("Mon 2006-01-02 15:04:05 MST")
				}
			}
		}
		if v, err := obj.GetProperty(sdDest + ".Service.MemoryCurrent"); err == nil {
			if m, _ := v.Value().(uint64); m != math.MaxUint64 {
				s.MemoryBytes = m
			}
		}
		if v, err := obj.GetProperty(sdDest + ".Service.MainPID"); err == nil {
			pid, _ := v.Value().(uint32)
			s.PID = int(pid)
		}
		list = append(list, s)
	}
	return list
}
