package provider

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/openai/openai-go/v4/packages/ssestream"
	"github.com/openai/openai-go/v4/responses"

	"lathe/internal/config"
)

type responseEvents struct {
	next   func() (responses.ResponseStreamEventUnion, error)
	close  func()
	socket *socketExchange
}

func (m *responsesModel) openEvents(ctx context.Context, req responseRequest) (responseEvents, error) {
	if m.options.Transport == config.TransportWS {
		return m.openSocket(ctx, req)
	}
	stream := m.api.NewStreaming(ctx, req.ResponseNewParams)
	if err := stream.Err(); err != nil {
		stream.Close()
		return responseEvents{}, fmt.Errorf("provider: Responses stream: %w", err)
	}
	return responseEvents{
		close: func() { stream.Close() },
		next: func() (responses.ResponseStreamEventUnion, error) {
			if stream.Next() {
				return stream.Current(), nil
			}
			err := stream.Err()
			var failure *ssestream.StreamError
			if errors.As(err, &failure) {
				err = responseEventError(err, "error", string(failure.Event.Data))
			}
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			return responses.ResponseStreamEventUnion{}, err
		},
	}, nil
}
