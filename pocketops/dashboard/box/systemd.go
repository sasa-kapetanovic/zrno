package box

// RestartUnit asks systemd to restart a unit. The dashboard's user may do
// this only for the units listed in the polkit rule
// (pocketops/polkit/50-zrno.rules); others fail with ErrNotAllowed.
func RestartUnit(unit string) error {
	c, err := Bus()
	if err != nil {
		return err
	}
	var job any
	err = c.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1").
		Call("org.freedesktop.systemd1.Manager.RestartUnit", 0, unit, "replace").Store(&job)
	return dbusErr(err)
}

// DashboardUnit is the dashboard's own systemd unit.
const DashboardUnit = "pocketops-dashboard.service"
