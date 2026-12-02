package upstream

import (
	"context"
	"errors"

	"sitia.nu/airgap/src/logging"
)

func shutdownTCPUpstream(ctx context.Context, stopFetching func(), done <-chan struct{}, transport TransportClient, finalStatus []byte) error {
	if adapter, ok := transport.(*TCPAdapter); ok {
		adapter.beginDrain()
	}
	aborted := make(chan struct{})
	stopAbort := context.AfterFunc(ctx, func() {
		if adapter, ok := transport.(*TCPAdapter); ok {
			adapter.Abort()
		} else {
			transport.Close()
		}
		close(aborted)
	})
	defer stopAbort()
	stopFetching()
	select {
	case <-done:
	case <-ctx.Done():
		<-aborted
		return ctx.Err()
	}
	var err error
	if len(finalStatus) > 0 && ctx.Err() == nil {
		err = transport.SendMessage(finalStatus)
	}
	if adapter, ok := transport.(*TCPAdapter); ok {
		err = errors.Join(err, adapter.CloseContext(ctx), adapter.drainFailure())
	} else {
		err = errors.Join(err, transport.Close())
	}
	if ctx.Err() != nil {
		return errors.Join(err, ctx.Err())
	}
	if err == nil {
		if adapter, ok := transport.(*TCPAdapter); ok && adapter.acks != nil {
			Logger.Info(logging.Event(logging.EventAppShutdown), "TCP shutdown completed; delivery confirmed by downstream Kafka")
		} else {
			Logger.Info(logging.Event(logging.EventAppShutdown), "TCP shutdown completed; delivery uses socket-write semantics")
		}
	}
	return err
}
