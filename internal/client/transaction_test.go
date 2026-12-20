// SPDX-FileCopyrightText: 2026 The Pion community <https://pion.ly>
// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/stun/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTransactionRegistryInitialSendFailureRollsBack(t *testing.T) {
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
	response := stun.MustBuild(
		stun.NewTransactionIDSetter(request.TransactionID),
		stun.NewType(stun.MethodBinding, stun.ClassSuccessResponse),
		transactionTestIntegrity(),
	)
	sendErr := errors.New("initial send failed") //nolint:err113 // test-local failure
	var sends atomic.Int32
	registry := NewTransactionRegistry(func([]byte) (int, error) {
		if sends.Add(1) == 1 {
			return 0, sendErr
		}

		return len(request.Raw), nil
	}, time.Hour)

	_, err := registry.Perform(request, transactionTestIntegrity(), nil)
	require.ErrorIs(t, err, sendErr)

	resultCh := make(chan *stun.Message, 1)
	go func() {
		result, _ := registry.Perform(request, transactionTestIntegrity(), nil)
		resultCh <- result
	}()
	require.Eventually(t, func() bool { return sends.Load() == 2 }, time.Second, time.Millisecond)
	registry.Complete(response)

	select {
	case result := <-resultCh:
		assert.Same(t, response, result)
	case <-time.After(time.Second):
		assert.Fail(t, "replacement transaction did not complete")
	}
}

func TestTransactionRegistryRejectsDuplicateLiveID(t *testing.T) {
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
	response := stun.MustBuild(
		stun.NewTransactionIDSetter(request.TransactionID),
		stun.NewType(stun.MethodBinding, stun.ClassSuccessResponse),
		transactionTestIntegrity(),
	)
	var sends atomic.Int32
	registry := NewTransactionRegistry(func(raw []byte) (int, error) {
		sends.Add(1)

		return len(raw), nil
	}, time.Hour)

	firstResult := make(chan *stun.Message, 1)
	go func() {
		result, _ := registry.Perform(request, transactionTestIntegrity(), nil)
		firstResult <- result
	}()
	require.Eventually(t, func() bool { return sends.Load() == 1 }, time.Second, time.Millisecond)

	_, err := registry.Perform(request, transactionTestIntegrity(), nil)
	require.ErrorIs(t, err, errTransactionAlreadyExists)
	assert.Equal(t, int32(1), sends.Load(), "a duplicate must not reach the socket")

	registry.Complete(response)
	select {
	case result := <-firstResult:
		assert.Same(t, response, result, "the original owner must remain live")
	case <-time.After(time.Second):
		assert.Fail(t, "original transaction did not complete")
	}
}

// A retired entry can still own a timer whose callback silently returns
// at the live-set check. Keep the entry while the send is blocked.
func blockedEntry(t *testing.T, registry *TransactionRegistry, request *stun.Message) *transactionRegistryEntry {
	t.Helper()
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	entry := registry.live[request.TransactionID]
	require.NotNil(t, entry)

	return entry
}

func TestTransactionRegistryAbortWinsBlockedInitialSend(t *testing.T) {
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
	sendStarted := make(chan struct{})
	gate := newPrepareGate(t)
	defer gate.release()
	registry := NewTransactionRegistry(func(raw []byte) (int, error) {
		close(sendStarted)
		<-gate.done

		return len(raw), nil
	}, time.Millisecond)

	resultCh := make(chan error, 1)
	go func() {
		_, err := registry.Perform(request, transactionTestIntegrity(), nil)
		resultCh <- err
	}()
	<-sendStarted
	entry := blockedEntry(t, registry, request)
	registry.AbortCurrent()
	gate.release()

	select {
	case err := <-resultCh:
		require.ErrorIs(t, err, net.ErrClosed)
	case <-time.After(time.Second):
		require.Fail(t, "aborted transaction did not wake")
	}
	assert.Nil(t, entry.timer, "claimed initial send must never arm a timer")
}

func TestTransactionRegistryCancellationClaimsLiveWait(t *testing.T) {
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
	response := stun.MustBuild(
		stun.NewTransactionIDSetter(request.TransactionID),
		stun.NewType(stun.MethodBinding, stun.ClassSuccessResponse),
		transactionTestIntegrity(),
	)
	sent := make(chan struct{})
	registry := NewTransactionRegistry(func(raw []byte) (int, error) {
		close(sent)

		return len(raw), nil
	}, time.Hour)
	ctx, cancel := context.WithCancelCause(context.Background())
	cause := errors.New("caller canceled") //nolint:err113 // test-local cause

	resultCh := make(chan error, 1)
	go func() {
		_, err := registry.PerformWithContext(ctx, request, transactionTestIntegrity())
		resultCh <- err
	}()
	<-sent
	cancel(cause)

	select {
	case err := <-resultCh:
		require.ErrorIs(t, err, cause)
	case <-time.After(time.Second):
		assert.Fail(t, "canceled transaction did not wake")
	}

	registry.Complete(response)
}

func TestTransactionRegistryExhaustionSendsSevenByteIdenticalRequests(t *testing.T) {
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
	expected := append([]byte(nil), request.Raw...)
	initialSent := make(chan struct{})
	var writes atomic.Int32
	registry := NewTransactionRegistry(func(raw []byte) (int, error) {
		assert.True(t, bytes.Equal(expected, raw), "every retry must preserve the supplied bytes")
		if writes.Add(1) == 1 {
			close(initialSent)
		}

		return len(raw), nil
	}, 5*time.Millisecond)

	resultCh := make(chan error, 1)
	go func() {
		_, err := registry.Perform(request, transactionTestIntegrity(), nil)
		resultCh <- err
	}()
	<-initialSent
	request.Raw[0] ^= 0xff

	select {
	case err := <-resultCh:
		require.ErrorIs(t, err, ErrTransactionTimeout)
	case <-time.After(2 * time.Second):
		assert.Fail(t, "transaction did not exhaust its retry budget")
	}
	assert.Equal(t, int32(7), writes.Load())
}

func TestTransactionRegistryResponseWinsBlockedInitialSend(t *testing.T) {
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
	response := stun.MustBuild(
		stun.NewTransactionIDSetter(request.TransactionID),
		stun.NewType(stun.MethodBinding, stun.ClassSuccessResponse),
		transactionTestIntegrity(),
	)
	sendStarted := make(chan struct{})
	gate := newPrepareGate(t)
	defer gate.release()
	var sends atomic.Int32
	registry := NewTransactionRegistry(func(raw []byte) (int, error) {
		sends.Add(1)
		close(sendStarted)
		<-gate.done

		return len(raw), nil
	}, time.Millisecond)

	resultCh := make(chan *stun.Message, 1)
	go func() {
		result, _ := registry.Perform(request, transactionTestIntegrity(), nil)
		resultCh <- result
	}()
	<-sendStarted
	entry := blockedEntry(t, registry, request)
	registry.Complete(response)
	gate.release()

	select {
	case result := <-resultCh:
		assert.Same(t, response, result)
	case <-time.After(time.Second):
		require.Fail(t, "response winner did not wake the blocked begin caller")
	}

	assert.Equal(t, int32(1), sends.Load(), "only the initial request should be sent")
	assert.Nil(t, entry.timer, "claimed initial send must never arm a timer")
}

func TestTransactionRegistryInitialSendErrorSurvivesAbort(t *testing.T) {
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
	sendStarted := make(chan struct{})
	releaseSend := make(chan struct{})
	sendErr := errors.New("blocked initial send failed") //nolint:err113 // test-local failure
	registry := NewTransactionRegistry(func([]byte) (int, error) {
		close(sendStarted)
		<-releaseSend

		return 0, sendErr
	}, time.Millisecond)

	resultCh := make(chan error, 1)
	go func() {
		_, err := registry.Perform(request, transactionTestIntegrity(), nil)
		resultCh <- err
	}()
	<-sendStarted
	registry.AbortCurrent()
	close(releaseSend)

	select {
	case err := <-resultCh:
		require.ErrorIs(t, err, sendErr)
	case <-time.After(time.Second):
		assert.Fail(t, "blocked send failure did not return")
	}
}

func TestTransactionRegistryClaimDuringBlockedRetryPreventsRearm(t *testing.T) {
	for _, claim := range []string{"response", "abort", "cancellation"} {
		t.Run(claim, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
				response := stun.MustBuild(
					stun.NewTransactionIDSetter(request.TransactionID),
					stun.NewType(stun.MethodBinding, stun.ClassSuccessResponse),
					transactionTestIntegrity(),
				)
				retryStarted := make(chan struct{})
				gate := newPrepareGate(t)
				defer gate.release()
				var sends atomic.Int32
				registry := NewTransactionRegistry(func(raw []byte) (int, error) {
					if sends.Add(1) == 2 {
						close(retryStarted)
						<-gate.done
					}

					return len(raw), nil
				}, time.Millisecond)
				defer registry.AbortCurrent()

				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				result := make(chan transactionResult, 1)
				go func() {
					var msg *stun.Message
					var err error
					if claim == "cancellation" {
						msg, err = registry.PerformWithContext(ctx, request, transactionTestIntegrity())
					} else {
						msg, err = registry.Perform(request, transactionTestIntegrity(), nil)
					}
					result <- transactionResult{msg: msg, err: err}
				}()
				<-retryStarted
				entry := blockedEntry(t, registry, request)
				var wantErr error
				switch claim {
				case "response":
					registry.Complete(response)
				case "abort":
					registry.AbortCurrent()
					wantErr = net.ErrClosed
				case "cancellation":
					wantErr = errFake
					cancel(wantErr)
				}

				// In particular cancel() only signals the waiter. It must actually
				// claim the transaction before the blocked write returns.
				select {
				case got := <-result:
					if wantErr == nil {
						require.NoError(t, got.err)
						assert.Same(t, response, got.msg)
					} else {
						require.ErrorIs(t, got.err, wantErr)
					}
				case <-time.After(time.Second):
					t.Fatal("claim did not wake the waiter while retry was blocked")
				}
				gate.release()
				synctest.Wait()
				// The firing timer is spent. A newly armed timer would still
				// be stoppable here, before virtual time advances again.
				if entry.timer != nil {
					assert.False(t, entry.timer.Stop(), "claimed retry rearmed its timer")
				}
				time.Sleep(2 * time.Millisecond)
				synctest.Wait()
				assert.Equal(t, int32(2), sends.Load())
			})
		})
	}
}

func TestTransactionRegistryWaitedRetryFailureRetires(t *testing.T) {
	request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
	response := stun.MustBuild(
		stun.NewTransactionIDSetter(request.TransactionID),
		stun.NewType(stun.MethodBinding, stun.ClassSuccessResponse),
		transactionTestIntegrity(),
	)
	retryErr := errors.New("retry failed") //nolint:err113 // test-local failure
	var sends atomic.Int32
	replacementStarted := make(chan struct{})
	releaseReplacement := make(chan struct{})
	registry := NewTransactionRegistry(func(raw []byte) (int, error) {
		sendNumber := sends.Add(1)
		if sendNumber == 2 {
			return 0, retryErr
		}
		if sendNumber == 3 {
			close(replacementStarted)
			<-releaseReplacement
		}

		return len(raw), nil
	}, time.Millisecond)

	_, err := registry.Perform(request, transactionTestIntegrity(), nil)
	require.ErrorIs(t, err, retryErr)
	assert.Equal(t, int32(2), sends.Load())

	resultCh := make(chan *stun.Message, 1)
	go func() {
		result, _ := registry.Perform(request, transactionTestIntegrity(), nil)
		resultCh <- result
	}()
	<-replacementStarted
	registry.Complete(response)
	close(releaseReplacement)
	select {
	case result := <-resultCh:
		assert.Same(t, response, result)
	case <-time.After(time.Second):
		assert.Fail(t, "replacement after retry failure did not complete")
	}
}

func TestTransactionRegistryFireAndForgetRetiresOnEveryTerminalPath(t *testing.T) {
	t.Run("response", func(t *testing.T) {
		request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
		response := stun.MustBuild(
			stun.NewTransactionIDSetter(request.TransactionID),
			stun.NewType(stun.MethodBinding, stun.ClassSuccessResponse),
			transactionTestIntegrity(),
		)
		var sends atomic.Int32
		registry := NewTransactionRegistry(func(raw []byte) (int, error) {
			sends.Add(1)

			return len(raw), nil
		}, time.Hour)

		err := registry.Start(request, transactionTestIntegrity())
		require.NoError(t, err)
		registry.Complete(response)
		err = registry.Start(request, transactionTestIntegrity())
		require.NoError(t, err, "the response must retire fire-and-forget ownership")
		assert.Equal(t, int32(2), sends.Load())
		registry.AbortCurrent()
	})

	t.Run("retransmit failure", func(t *testing.T) {
		request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
		retryErr := errors.New("retry failed") //nolint:err113 // test-local failure
		var sends atomic.Int32
		registry := NewTransactionRegistry(func(raw []byte) (int, error) {
			if sends.Add(1) == 2 {
				return 0, retryErr
			}

			return len(raw), nil
		}, time.Millisecond)

		err := registry.Start(request, transactionTestIntegrity())
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			performErr := registry.Start(request, transactionTestIntegrity())

			return performErr == nil
		}, time.Second, time.Millisecond, "a failed retry must retire fire-and-forget ownership")
		registry.AbortCurrent()
	})

	t.Run("exhaustion", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			request := stun.MustBuild(stun.TransactionID, stun.BindingRequest, transactionTestIntegrity())
			var sends atomic.Int32
			registry := NewTransactionRegistry(func(raw []byte) (int, error) {
				sends.Add(1)

				return len(raw), nil
			}, time.Millisecond)

			defer registry.AbortCurrent()
			require.NoError(t, registry.Start(request, transactionTestIntegrity()))
			// Seven sends at 0, 1, 3, 7, 15, 31 and 63 ms. The next deadline retires the ID.
			time.Sleep(127*time.Millisecond - time.Nanosecond)
			synctest.Wait()
			require.Equal(t, int32(7), sends.Load())
			require.ErrorIs(t, registry.Start(request, transactionTestIntegrity()), errTransactionAlreadyExists)
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			require.NoError(t, registry.Start(request, transactionTestIntegrity()), "exhaustion must retire fire-and-forget ownership")
			assert.Equal(t, int32(8), sends.Load())
		})
	})
}

func transactionTestIntegrity() stun.MessageIntegrity {
	return stun.NewShortTermIntegrity("transaction-test-key")
}
