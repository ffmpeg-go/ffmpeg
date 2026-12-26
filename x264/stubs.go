package x264

type lookahead[P sample] struct{}
type unitWriter struct{}
type rateControl[P sample] struct{}

func (r *rateControl[P]) macroblockQuantizer(h *coder[P]) int { return 0 }

// InfoConstant x
const InfoConstant uint8 = 1

var _ = (&coder[uint8]{}).decideMacroblock

var _ = (&coder[uint8]{}).encodeMacroblock
var _ = (&coder[uint16]{}).encodeMacroblock
var _ entropyCoder = &cabacCoder[uint8]{}
var _ entropyCoder = &cavlcCoder[uint8]{}

var _ = (&coder[uint8]{}).search
var _ = (&coder[uint8]{}).refinePair
var _ = (&coder[uint8]{}).refineExact
