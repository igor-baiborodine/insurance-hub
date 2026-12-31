package service

import "context"

// CallObserver starts one observed dependency call; the returned function records its outcome.
type CallObserver interface {
	Start(
		ctx context.Context,
		dependency string,
		operation string,
	) (context.Context, func(context.Context, string))
}
