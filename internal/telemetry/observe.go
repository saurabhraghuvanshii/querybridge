package telemetry

import (
	"context"
	"runtime"
	"runtime/metrics"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

func attributeString(k, v string) attribute.KeyValue { return attribute.String(k, v) }

// PoolStats describes database connections. Waits and WaitSeconds add up
// since the start.
type PoolStats struct {
	InUse, Idle, Max int64
	Waits            int64 // acquisitions that found no idle connection
	WaitSeconds      float64
}

// Sources are read whenever metrics are exported. Keys are constants.
type Sources struct {
	Pools map[string]func() PoolStats
	// Limits return how many slots are in use and how many there are.
	Limits map[string]func() (inUse, limit int)
	// Circuits return 0 (closed), 1 (half open) or 2 (open).
	Circuits map[string]func() int
}

// Observe starts reporting s, and the process's memory and goroutines.
func (t *Telemetry) Observe(s Sources) error {
	if t == nil {
		return nil
	}
	var err error
	gauge := func(name, unit, text string) metric.Int64ObservableGauge {
		g, e := t.meter.Int64ObservableGauge(name, metric.WithUnit(unit), metric.WithDescription(text))
		if e != nil {
			err = e
		}
		return g
	}
	conns := gauge("querybridge.db.connections", "{connection}", "Database connections by pool and state.")
	connsMax := gauge("querybridge.db.connections.max", "{connection}", "Most connections a pool may open.")
	inUse := gauge("querybridge.limit.in_use", "{slot}", "Slots of a concurrency limit in use.")
	limit := gauge("querybridge.limit.max", "{slot}", "Slots of a concurrency limit.")
	circuit := gauge("querybridge.circuit.state", "1", "0 closed, 1 half open, 2 open.")
	memory := gauge("go.memory.used", "By", "Memory the Go runtime holds.")
	goroutines := gauge("go.goroutine.count", "{goroutine}", "Live goroutines.")
	if err != nil {
		return err
	}
	waits, err := t.meter.Int64ObservableCounter("querybridge.db.waits", metric.WithUnit("{acquisition}"),
		metric.WithDescription("Acquisitions that had to wait for a connection."))
	if err != nil {
		return err
	}
	waited, err := t.meter.Float64ObservableCounter("querybridge.db.wait.duration", metric.WithUnit("s"),
		metric.WithDescription("Time spent waiting for a connection."))
	if err != nil {
		return err
	}
	_, err = t.meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		for name, read := range s.Pools {
			p, pool := read(), attribute.String("pool", name)
			o.ObserveInt64(conns, p.InUse, metric.WithAttributes(pool, attribute.String("state", "in_use")))
			o.ObserveInt64(conns, p.Idle, metric.WithAttributes(pool, attribute.String("state", "idle")))
			o.ObserveInt64(connsMax, p.Max, metric.WithAttributes(pool))
			o.ObserveInt64(waits, p.Waits, metric.WithAttributes(pool))
			o.ObserveFloat64(waited, p.WaitSeconds, metric.WithAttributes(pool))
		}
		for name, read := range s.Limits {
			used, n := read()
			attrs := metric.WithAttributes(attribute.String("limit", name))
			o.ObserveInt64(inUse, int64(used), attrs)
			o.ObserveInt64(limit, int64(n), attrs)
		}
		for name, read := range s.Circuits {
			o.ObserveInt64(circuit, int64(read()), metric.WithAttributes(attribute.String("circuit", name)))
		}
		sample := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
		metrics.Read(sample)
		o.ObserveInt64(memory, int64(sample[0].Value.Uint64()-sample[1].Value.Uint64()))
		o.ObserveInt64(goroutines, int64(runtime.NumGoroutine()))
		return nil
	}, conns, connsMax, waits, waited, inUse, limit, circuit, memory, goroutines)
	return err
}
