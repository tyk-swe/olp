package estimate

const (
	TokensPerMessage   = 3
	TokensPerName      = 1
	ReplyPrimingTokens = 3
)

type Framing struct {
	PerMessage, PerName, Reply int64
}

func (c Counter) Framing() Framing {
	switch c.family {
	case FamilyOpenAIO200k, FamilyOpenAICL100k:
		return Framing{PerMessage: TokensPerMessage, PerName: TokensPerName, Reply: ReplyPrimingTokens}
	}
	return Framing{}
}

func (f Framing) Overhead(messages, names int) int64 {
	if messages <= 0 {
		return 0
	}
	return int64(messages)*f.PerMessage + int64(names)*f.PerName + f.Reply
}
