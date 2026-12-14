package pocketnet

// PocketNet's tables and queries. All SQL here is portable (see package
// store): "?" placeholders, TEXT ids, INTEGER unix time / 0-1 booleans,
// ON CONFLICT upserts. Only the migrations differ per dialect.

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"pocketops/dashboard/store"
)

const schemaV1 = `
CREATE TABLE net_networks (
	id          TEXT PRIMARY KEY,          -- HashID(gateway MAC, subnet): same on every box
	gateway_mac TEXT NOT NULL,
	subnet      TEXT NOT NULL,
	ssid        TEXT NOT NULL DEFAULT '',
	label       TEXT NOT NULL DEFAULT '',
	first_seen  INTEGER NOT NULL,
	last_seen   INTEGER NOT NULL
) STRICT;

CREATE TABLE net_devices (
	id               TEXT PRIMARY KEY,     -- HashID(network, MAC)
	network_id       TEXT NOT NULL REFERENCES net_networks (id) ON DELETE CASCADE,
	mac              TEXT NOT NULL,
	ip               TEXT NOT NULL,
	name             TEXT NOT NULL DEFAULT '',
	vendor           TEXT NOT NULL DEFAULT '',
	random_mac       INTEGER NOT NULL DEFAULT 0,
	label            TEXT NOT NULL DEFAULT '',
	online           INTEGER NOT NULL DEFAULT 0,
	ports_checked_at INTEGER NOT NULL DEFAULT 0,
	first_seen       INTEGER NOT NULL,
	last_seen        INTEGER NOT NULL
) STRICT;
CREATE INDEX net_devices_network ON net_devices (network_id);

CREATE TABLE net_ports (                -- currently open ports
	device_id  TEXT NOT NULL REFERENCES net_devices (id) ON DELETE CASCADE,
	port       INTEGER NOT NULL,
	service    TEXT NOT NULL,
	first_seen INTEGER NOT NULL,
	PRIMARY KEY (device_id, port)
) STRICT;

CREATE TABLE net_scans (
	id         TEXT PRIMARY KEY,           -- NewID (UUIDv7)
	box_id     TEXT NOT NULL,
	network_id TEXT NOT NULL REFERENCES net_networks (id) ON DELETE CASCADE,
	started    INTEGER NOT NULL,
	finished   INTEGER NOT NULL,
	ports      INTEGER NOT NULL,
	online     INTEGER NOT NULL
) STRICT;
CREATE INDEX net_scans_network ON net_scans (network_id, started);

CREATE TABLE net_events (               -- what changed: new, joined, left, ip, port_open, port_closed
	id         TEXT PRIMARY KEY,
	scan_id    TEXT NOT NULL REFERENCES net_scans (id) ON DELETE CASCADE,
	network_id TEXT NOT NULL,
	device_id  TEXT NOT NULL REFERENCES net_devices (id) ON DELETE CASCADE,
	t          INTEGER NOT NULL,
	kind       TEXT NOT NULL,
	detail     TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX net_events_network ON net_events (network_id, t);
`

// pg derives the PostgreSQL form of a SQLite migration: no STRICT, and
// 64-bit integers for unix time.
func pg(q string) string {
	return strings.ReplaceAll(strings.ReplaceAll(q, ") STRICT;", ");"), "INTEGER", "BIGINT")
}

// v2: what an open port said it is (Server header, SSH/FTP greeting).
const schemaV2 = `ALTER TABLE net_ports ADD COLUMN banner TEXT NOT NULL DEFAULT ''`

// Append-only: never edit a step that has shipped.
var migrations = []store.Migration{
	{SQLite: schemaV1, Postgres: pg(schemaV1)},
	{SQLite: schemaV2, Postgres: schemaV2},
}

type netDB struct{ db *store.DB }

// --- write: one scan -------------------------------------------------------------

type fingerprint struct {
	GatewayMAC string
	Subnet     string
	SSID       string
}

func (f fingerprint) id() string { return store.HashID("net", f.GatewayMAC, f.Subnet) }

type seenDevice struct {
	MAC, IP, Name, Vendor string
	RandomMAC             bool
	Ports                 []Port // nil = not checked this scan
}

type scanResult struct {
	Net               fingerprint
	Started, Finished int64
	WithPorts         bool
	Devices           []seenDevice
}

type prevDevice struct {
	id, ip       string
	online       bool
	portsChecked bool
}

// saveScan stores a scan and turns the difference to the previous state
// into events. Returns the network id.
func (n *netDB) saveScan(ctx context.Context, r scanResult, keepDays int) (string, error) {
	netID := r.Net.id()
	now := r.Finished
	err := n.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			INSERT INTO net_networks (id, gateway_mac, subnet, ssid, first_seen, last_seen)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET last_seen = excluded.last_seen,
				ssid = CASE WHEN excluded.ssid <> '' THEN excluded.ssid ELSE net_networks.ssid END`,
			netID, r.Net.GatewayMAC, r.Net.Subnet, r.Net.SSID, now, now); err != nil {
			return err
		}
		scanID := store.NewID()
		if _, err := tx.Exec(`INSERT INTO net_scans (id, box_id, network_id, started, finished, ports, online)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			scanID, n.db.BoxID, netID, r.Started, r.Finished, b2i(r.WithPorts), len(r.Devices)); err != nil {
			return err
		}
		event := func(devID, kind, detail string) error {
			_, err := tx.Exec(`INSERT INTO net_events (id, scan_id, network_id, device_id, t, kind, detail)
				VALUES (?, ?, ?, ?, ?, ?, ?)`, store.NewID(), scanID, netID, devID, now, kind, detail)
			return err
		}

		// previous state of this network
		prev := map[string]prevDevice{}
		rows, err := tx.Query(`SELECT id, mac, ip, online, ports_checked_at FROM net_devices WHERE network_id = ?`, netID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var p prevDevice
			var mac string
			var online, checked int64
			if err := rows.Scan(&p.id, &mac, &p.ip, &online, &checked); err != nil {
				rows.Close()
				return err
			}
			p.online, p.portsChecked = online == 1, checked > 0
			prev[mac] = p
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		baseline := len(prev) == 0 // first scan of this network: no "new device" noise
		seen := map[string]bool{}
		for _, d := range r.Devices {
			seen[d.MAC] = true
			devID := store.HashID("dev", netID, d.MAC)
			p, known := prev[d.MAC]
			if _, err := tx.Exec(`
				INSERT INTO net_devices (id, network_id, mac, ip, name, vendor, random_mac, online, first_seen, last_seen)
				VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
				ON CONFLICT (id) DO UPDATE SET ip = excluded.ip, online = 1, last_seen = excluded.last_seen,
					vendor = excluded.vendor, random_mac = excluded.random_mac,
					name = CASE WHEN excluded.name <> '' THEN excluded.name ELSE net_devices.name END`,
				devID, netID, d.MAC, d.IP, d.Name, d.Vendor, b2i(d.RandomMAC), now, now); err != nil {
				return err
			}
			switch {
			case !known:
				if !baseline {
					err = event(devID, "new", d.IP)
				}
			case !p.online:
				err = event(devID, "joined", d.IP)
			}
			if err != nil {
				return err
			}
			if known && p.ip != d.IP {
				if err := event(devID, "ip", p.ip+" → "+d.IP); err != nil {
					return err
				}
			}
			if d.Ports != nil {
				if err := savePorts(tx, devID, d.Ports, known && p.portsChecked, now, event); err != nil {
					return err
				}
			}
		}
		for mac, p := range prev {
			if p.online && !seen[mac] {
				if _, err := tx.Exec(`UPDATE net_devices SET online = 0 WHERE id = ?`, p.id); err != nil {
					return err
				}
				if err := event(p.id, "left", p.ip); err != nil {
					return err
				}
			}
		}

		// retention: scans and their events older than keepDays
		_, err = tx.Exec(`DELETE FROM net_scans WHERE finished < ?`, now-int64(keepDays)*86400)
		return err
	})
	return netID, err
}

// savePorts replaces the device's open ports; with a previous check to
// compare against, the difference becomes port_open / port_closed events.
func savePorts(tx *store.Tx, devID string, ports []Port, compare bool, now int64, event func(string, string, string) error) error {
	old := map[int]string{}
	rows, err := tx.Query(`SELECT port, service FROM net_ports WHERE device_id = ?`, devID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var p int
		var s string
		if err := rows.Scan(&p, &s); err != nil {
			rows.Close()
			return err
		}
		old[p] = s
	}
	rows.Close()

	cur := map[int]bool{}
	for _, p := range ports {
		cur[p.Port] = true
		// upsert: an already-open port keeps first_seen but takes the new banner
		if _, err := tx.Exec(`INSERT INTO net_ports (device_id, port, service, banner, first_seen) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (device_id, port) DO UPDATE SET service = excluded.service, banner = excluded.banner`,
			devID, p.Port, p.Service, p.Banner, now); err != nil {
			return err
		}
		if _, ok := old[p.Port]; ok {
			continue
		}
		if compare {
			name := p.Service
			if pr := product(p.Port, p.Banner); pr != "" {
				name = pr
			}
			if err := event(devID, "port_open", fmt.Sprintf("%d %s", p.Port, name)); err != nil {
				return err
			}
		}
	}
	for p, s := range old {
		if cur[p] {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM net_ports WHERE device_id = ? AND port = ?`, devID, p); err != nil {
			return err
		}
		if compare {
			if err := event(devID, "port_closed", fmt.Sprintf("%d %s", p, s)); err != nil {
				return err
			}
		}
	}
	_, err = tx.Exec(`UPDATE net_devices SET ports_checked_at = ? WHERE id = ?`, now, devID)
	return err
}

// --- read -------------------------------------------------------------------------

type Network struct {
	ID         string `json:"id"`
	GatewayMAC string `json:"gatewayMac"`
	Subnet     string `json:"subnet"`
	SSID       string `json:"ssid"`
	Label      string `json:"label"`
	FirstSeen  int64  `json:"firstSeen"`
	LastSeen   int64  `json:"lastSeen"`
	Devices    int    `json:"devices"`
	Online     int    `json:"online"`
	LastScan   *Scan  `json:"lastScan"`
}

type Scan struct {
	Started  int64 `json:"started"`
	Finished int64 `json:"finished"`
	Ports    bool  `json:"ports"`
	Online   int   `json:"online"`
}

func (n *netDB) networks() ([]Network, error) {
	rows, err := n.db.Query(`
		SELECT w.id, w.gateway_mac, w.subnet, w.ssid, w.label, w.first_seen, w.last_seen,
			(SELECT COUNT(*) FROM net_devices d WHERE d.network_id = w.id),
			(SELECT COUNT(*) FROM net_devices d WHERE d.network_id = w.id AND d.online = 1)
		FROM net_networks w ORDER BY w.last_seen DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Network{}
	for rows.Next() {
		var w Network
		if err := rows.Scan(&w.ID, &w.GatewayMAC, &w.Subnet, &w.SSID, &w.Label, &w.FirstSeen, &w.LastSeen, &w.Devices, &w.Online); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].LastScan = n.lastScan(out[i].ID)
	}
	return out, nil
}

func (n *netDB) lastScan(netID string) *Scan {
	var s Scan
	var ports int64
	err := n.db.QueryRow(`SELECT started, finished, ports, online FROM net_scans
		WHERE network_id = ? ORDER BY started DESC LIMIT 1`, netID).Scan(&s.Started, &s.Finished, &ports, &s.Online)
	if err != nil {
		return nil
	}
	s.Ports = ports == 1
	return &s
}

func (n *netDB) devices(netID string) ([]Device, error) {
	ports := map[string][]Port{}
	prow, err := n.db.Query(`SELECT p.device_id, p.port, p.service, p.banner FROM net_ports p
		JOIN net_devices d ON d.id = p.device_id WHERE d.network_id = ? ORDER BY p.port`, netID)
	if err != nil {
		return nil, err
	}
	for prow.Next() {
		var id string
		var p Port
		if err := prow.Scan(&id, &p.Port, &p.Service, &p.Banner); err != nil {
			prow.Close()
			return nil, err
		}
		p.Product = product(p.Port, p.Banner) // derived on read: a better table fixes old scans too
		ports[id] = append(ports[id], p)
	}
	prow.Close()

	rows, err := n.db.Query(`SELECT id, mac, ip, name, vendor, random_mac, label, online, ports_checked_at, first_seen, last_seen
		FROM net_devices WHERE network_id = ?`, netID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		var d Device
		var random, online, checked int64
		if err := rows.Scan(&d.ID, &d.MAC, &d.IP, &d.Name, &d.Vendor, &random, &d.Label, &online, &checked, &d.FirstSeen, &d.LastSeen); err != nil {
			return nil, err
		}
		d.RandomMAC, d.Online = random == 1, online == 1
		if checked > 0 {
			d.Ports = append([]Port{}, ports[d.ID]...)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

type Event struct {
	T      int64  `json:"t"`
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	Device string `json:"device"` // label, name, vendor or IP
	DevIP  string `json:"ip"`
}

// EventPage: one page of a network's changes, newest first.
type EventPage struct {
	Events []Event `json:"events"`
	Total  int     `json:"total"` // all changes kept for this network
	Offset int     `json:"offset"`
	Limit  int     `json:"limit"`
}

func (n *netDB) eventPage(netID string, offset, limit int) (EventPage, error) {
	p := EventPage{Offset: offset, Limit: limit}
	if err := n.db.QueryRow(`SELECT COUNT(*) FROM net_events WHERE network_id = ?`, netID).Scan(&p.Total); err != nil {
		return p, err
	}
	var err error
	p.Events, err = n.events(netID, offset, limit)
	return p, err
}

func (n *netDB) events(netID string, offset, limit int) ([]Event, error) {
	rows, err := n.db.Query(`
		SELECT e.t, e.kind, e.detail, d.label, d.name, d.vendor, d.ip
		FROM net_events e JOIN net_devices d ON d.id = e.device_id
		WHERE e.network_id = ? ORDER BY e.t DESC, e.id DESC LIMIT ? OFFSET ?`, netID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var label, name, vendor string
		if err := rows.Scan(&e.T, &e.Kind, &e.Detail, &label, &name, &vendor, &e.DevIP); err != nil {
			return nil, err
		}
		e.Device = firstNonEmpty(label, name, vendor, e.DevIP)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (n *netDB) setLabel(kind, id, label string) error {
	table := map[string]string{"device": "net_devices", "network": "net_networks"}[kind]
	if table == "" {
		return fmt.Errorf("unknown kind %q", kind)
	}
	res, err := n.db.Exec(`UPDATE `+table+` SET label = ? WHERE id = ?`, label, id)
	if err != nil {
		return err
	}
	if c, _ := res.RowsAffected(); c == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}
