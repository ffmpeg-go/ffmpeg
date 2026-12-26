package x264

type unitWriter struct{}
type rateControl[P sample] struct{}

func (r *rateControl[P]) macroblockQuantizer(h *coder[P]) int        { return 0 }
func (r *rateControl[P]) pictureType(h *coder[P], n int) PictureType { return 0 }

// InfoConstant x
const InfoConstant uint8 = 1
