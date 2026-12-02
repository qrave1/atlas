package store

import "context"

type conversationKey struct{}

// WithConversation selects the dialog state for this request.
func WithConversation(ctx context.Context, id int) context.Context {
	return context.WithValue(ctx, conversationKey{}, id)
}

func conversationID(ctx context.Context) int {
	id, _ := ctx.Value(conversationKey{}).(int)
	return id
}
