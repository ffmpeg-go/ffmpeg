// Elements of the headers of AV1
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from libavcodec/cbs_av1.h and libavcodec/av1.h in FFmpeg 9.1.

package av1

// These constants have the names from the specification.
const (
	maxOperatingPoints = 32
	numRefFrames       = 8
	refsPerFrame       = 7
	totalRefsPerFrame  = 8
	primaryRefNone     = 7

	maxTileWidth = 4096
	maxTileArea  = 4096 * 2304
	maxTileRows  = 64
	maxTileCols  = 64

	maxSegments = 8
	segLvlMax   = 8
	segLvlAltQ  = 0

	selectScreenContentTools = 2
	selectIntegerMV          = 2

	superresNum      = 8
	superresDenomMin = 9

	interpolationFilterSwitchable = 4
	restoreNone                   = 0

	gmAbsAlphaBits     = 12
	gmAbsTransOnlyBits = 9
	gmAbsTransBits     = 12

	scalabilitySS = 14

	unspecifiedColor = 2 // The code for primaries, transfer characteristics and matrix coefficients that are not known.
)

// These are the types of frames.
const (
	frameKey = iota
	frameInter
	frameIntraOnly
	frameSwitch
)

// These are the references of a frame.
const (
	refFrameLast = iota + 1
	refFrameLast2
	refFrameLast3
	refFrameGolden
	refFrameBwdref
	refFrameAltref2
	refFrameAltref
)

// These are the positions of the chroma samples.
const (
	cspUnknown = iota
	cspVertical
	cspColocated
)

// These are the modes for the size of a transform.
const (
	only4x4 = iota
	txModeLargest
	txModeSelect
)

// These are the types of metadata.
const (
	metadataTypeHDRCLL = iota + 1
	metadataTypeHDRMDCV
	metadataTypeScalability
	metadataTypeITUTT35
	metadataTypeTimecode
)

// RawOBUHeader contains the header of a unit.
type RawOBUHeader struct {
	ForbiddenBit  int
	Type          int
	ExtensionFlag bool
	HasSizeField  bool
	Reserved1bit  int

	TemporalID                   int
	SpatialID                    int
	ExtensionHeaderReserved3bits int
}

// RawColorConfig contains the format of the samples and the colors.
type RawColorConfig struct {
	HighBitdepth bool
	TwelveBit    bool
	MonoChrome   bool

	ColorDescriptionPresentFlag bool
	ColorPrimaries              int
	TransferCharacteristics     int
	MatrixCoefficients          int

	ColorRange           bool
	SubsamplingX         bool
	SubsamplingY         bool
	ChromaSamplePosition int
	SeparateUVDeltaQ     bool
}

// RawTimingInfo contains the unit of time.
type RawTimingInfo struct {
	NumUnitsInDisplayTick int
	TimeScale             int

	EqualPictureInterval     bool
	NumTicksPerPictureMinus1 int
}

// RawDecoderModelInfo contains the sizes of the elements about the buffer of the decoder.
type RawDecoderModelInfo struct {
	BufferDelayLengthMinus1           int
	NumUnitsInDecodingTick            int
	BufferRemovalTimeLengthMinus1     int
	FramePresentationTimeLengthMinus1 int
}

// RawSequenceHeader contains a sequence header.
type RawSequenceHeader struct {
	SeqProfile                int
	StillPicture              bool
	ReducedStillPictureHeader bool

	TimingInfoPresentFlag          bool
	DecoderModelInfoPresentFlag    bool
	InitialDisplayDelayPresentFlag bool
	OperatingPointsCntMinus1       int

	TimingInfo       RawTimingInfo
	DecoderModelInfo RawDecoderModelInfo

	OperatingPointIDC                   [maxOperatingPoints]int
	SeqLevelIdx                         [maxOperatingPoints]int
	SeqTier                             [maxOperatingPoints]bool
	DecoderModelPresentForThisOp        [maxOperatingPoints]bool
	DecoderBufferDelay                  [maxOperatingPoints]int
	EncoderBufferDelay                  [maxOperatingPoints]int
	LowDelayModeFlag                    [maxOperatingPoints]bool
	InitialDisplayDelayPresentForThisOp [maxOperatingPoints]bool
	InitialDisplayDelayMinus1           [maxOperatingPoints]int

	FrameWidthBitsMinus1  int
	FrameHeightBitsMinus1 int
	MaxFrameWidthMinus1   int
	MaxFrameHeightMinus1  int

	FrameIDNumbersPresentFlag     bool
	DeltaFrameIDLengthMinus2      int
	AdditionalFrameIDLengthMinus1 int

	Use128x128Superblock     bool
	EnableFilterIntra        bool
	EnableIntraEdgeFilter    bool
	EnableInterintraCompound bool
	EnableMaskedCompound     bool
	EnableWarpedMotion       bool
	EnableDualFilter         bool

	EnableOrderHint   bool
	EnableJntComp     bool
	EnableRefFrameMVs bool

	SeqChooseScreenContentTools bool
	SeqForceScreenContentTools  int
	SeqChooseIntegerMV          bool
	SeqForceIntegerMV           int

	OrderHintBitsMinus1 int

	EnableSuperres    bool
	EnableCDEF        bool
	EnableRestoration bool

	ColorConfig RawColorConfig

	FilmGrainParamsPresent bool
}

// RawFilmGrainParams contains the film grain.
type RawFilmGrainParams struct {
	ApplyGrain            bool
	GrainSeed             int
	UpdateGrain           bool
	FilmGrainParamsRefIdx int
	NumYPoints            int
	PointYValue           [14]int
	PointYScaling         [14]int
	ChromaScalingFromLuma bool
	NumCbPoints           int
	PointCbValue          [10]int
	PointCbScaling        [10]int
	NumCrPoints           int
	PointCrValue          [10]int
	PointCrScaling        [10]int
	GrainScalingMinus8    int
	ArCoeffLag            int
	ArCoeffsYPlus128      [24]int
	ArCoeffsCbPlus128     [25]int
	ArCoeffsCrPlus128     [25]int
	ArCoeffShiftMinus6    int
	GrainScaleShift       int
	CbMult                int
	CbLumaMult            int
	CbOffset              int
	CrMult                int
	CrLumaMult            int
	CrOffset              int
	OverlapFlag           bool
	ClipToRestrictedRange bool
}

// RawFrameHeader contains a frame header.
type RawFrameHeader struct {
	ShowExistingFrame     bool
	FrameToShowMapIdx     int
	FramePresentationTime int
	DisplayFrameID        int

	FrameType     int
	ShowFrame     bool
	ShowableFrame bool

	ErrorResilientMode      bool
	DisableCDFUpdate        bool
	AllowScreenContentTools bool
	ForceIntegerMV          bool

	CurrentFrameID        int
	FrameSizeOverrideFlag bool
	OrderHint             int

	BufferRemovalTimePresentFlag bool
	BufferRemovalTime            [maxOperatingPoints]int

	PrimaryRefFrame             int
	FrameWidthMinus1            int
	FrameHeightMinus1           int
	UseSuperres                 bool
	CodedDenom                  int
	RenderAndFrameSizeDifferent bool
	RenderWidthMinus1           int
	RenderHeightMinus1          int

	FoundRef [refsPerFrame]bool

	RefreshFrameFlags       int
	AllowIntrabc            bool
	RefOrderHint            [numRefFrames]int
	FrameRefsShortSignaling bool
	LastFrameIdx            int
	GoldenFrameIdx          int
	RefFrameIdx             [refsPerFrame]int
	DeltaFrameIDMinus1      [refsPerFrame]int

	AllowHighPrecisionMV   bool
	IsFilterSwitchable     bool
	InterpolationFilter    int
	IsMotionModeSwitchable bool
	UseRefFrameMVs         bool

	DisableFrameEndUpdateCDF bool

	UniformTileSpacingFlag bool
	TileColsLog2           int
	TileRowsLog2           int
	TileStartColSb         [maxTileCols]int
	TileStartRowSb         [maxTileCols]int
	WidthInSbsMinus1       [maxTileCols]int
	HeightInSbsMinus1      [maxTileRows]int
	ContextUpdateTileID    int
	TileSizeBytesMinus1    int

	// The coder calculates these values from the other elements.
	TileCols int
	TileRows int

	BaseQIdx     int
	DeltaQYDc    int
	DiffUVDelta  bool
	DeltaQUDc    int
	DeltaQUAc    int
	DeltaQVDc    int
	DeltaQVAc    int
	UsingQmatrix bool
	QmY          int
	QmU          int
	QmV          int

	SegmentationEnabled        bool
	SegmentationUpdateMap      bool
	SegmentationTemporalUpdate bool
	SegmentationUpdateData     bool
	FeatureEnabled             [maxSegments][segLvlMax]bool
	FeatureValue               [maxSegments][segLvlMax]int

	DeltaQPresent  bool
	DeltaQRes      int
	DeltaLFPresent bool
	DeltaLFRes     int
	DeltaLFMulti   bool

	LoopFilterLevel        [4]int
	LoopFilterSharpness    int
	LoopFilterDeltaEnabled bool
	LoopFilterDeltaUpdate  bool
	UpdateRefDelta         [totalRefsPerFrame]bool
	LoopFilterRefDeltas    [totalRefsPerFrame]int
	UpdateModeDelta        [2]bool
	LoopFilterModeDeltas   [2]int

	CDEFDampingMinus3 int
	CDEFBits          int
	CDEFYPriStrength  [8]int
	CDEFYSecStrength  [8]int
	CDEFUVPriStrength [8]int
	CDEFUVSecStrength [8]int

	LRType      [3]int
	LRUnitShift int
	LRUVShift   int

	TxMode          int
	ReferenceSelect bool
	SkipModePresent bool

	AllowWarpedMotion bool
	ReducedTxSet      bool

	IsGlobal      [totalRefsPerFrame]bool
	IsRotZoom     [totalRefsPerFrame]bool
	IsTranslation [totalRefsPerFrame]bool
	GmParams      [totalRefsPerFrame][6]int

	FilmGrain RawFilmGrainParams
}

// RawTileGroup contains the header of a group of tiles.
type RawTileGroup struct {
	TileStartAndEndPresentFlag bool
	TgStart                    int
	TgEnd                      int

	Tiles []byte // The data of the tiles.
}

// RawTileList contains the header of a list of tiles.
type RawTileList struct {
	OutputFrameWidthInTilesMinus1  int
	OutputFrameHeightInTilesMinus1 int
	TileCountMinus1                int

	Tiles []byte // The data of the tiles.
}

// RawMetadataHDRCLL contains the light level of the content.
type RawMetadataHDRCLL struct {
	MaxCll  int
	MaxFall int
}

// RawMetadataHDRMDCV contains the colors of the display of the author.
type RawMetadataHDRMDCV struct {
	PrimaryChromaticityX    [3]int
	PrimaryChromaticityY    [3]int
	WhitePointChromaticityX int
	WhitePointChromaticityY int
	LuminanceMax            int
	LuminanceMin            int
}

// RawMetadataScalability contains the structure of the layers.
type RawMetadataScalability struct {
	ScalabilityModeIDC                        int
	SpatialLayersCntMinus1                    int
	SpatialLayerDimensionsPresentFlag         bool
	SpatialLayerDescriptionPresentFlag        bool
	TemporalGroupDescriptionPresentFlag       bool
	ScalabilityStructureReserved3bits         int
	SpatialLayerMaxWidth                      [4]int
	SpatialLayerMaxHeight                     [4]int
	SpatialLayerRefID                         [4]int
	TemporalGroupSize                         int
	TemporalGroupTemporalID                   [255]int
	TemporalGroupTemporalSwitchingUpPointFlag [255]bool
	TemporalGroupSpatialSwitchingUpPointFlag  [255]bool
	TemporalGroupRefCnt                       [255]int
	TemporalGroupRefPicDiff                   [255][7]int
}

// RawMetadataITUTT35 contains metadata with a format from the recommendation ITU-T T.35.
type RawMetadataITUTT35 struct {
	CountryCode          int
	CountryCodeExtension int

	Payload []byte
}

// RawMetadataTimecode contains a timecode.
type RawMetadataTimecode struct {
	CountingType      int
	FullTimestampFlag bool
	DiscontinuityFlag bool
	CntDroppedFlag    bool
	NFrames           int
	SecondsValue      int
	MinutesValue      int
	HoursValue        int
	SecondsFlag       bool
	MinutesFlag       bool
	HoursFlag         bool
	TimeOffsetLength  int
	TimeOffsetValue   int
}

// RawMetadata contains one type of metadata. The pointer for the type is not nil.
type RawMetadata struct {
	Type int

	HDRCLL      *RawMetadataHDRCLL
	HDRMDCV     *RawMetadataHDRMDCV
	Scalability *RawMetadataScalability
	ITUTT35     *RawMetadataITUTT35
	Timecode    *RawMetadataTimecode
	Unknown     []byte
}

// OBU contains the elements of a unit. It is the Content of a [cbs.Unit]. The pointers that are not nil agree with the type of
// the unit. A unit of the type [Frame] has a frame header and a group of tiles.
type OBU struct {
	Header RawOBUHeader

	SequenceHeader *RawSequenceHeader
	FrameHeader    *RawFrameHeader
	TileGroup      *RawTileGroup
	TileList       *RawTileList
	Metadata       *RawMetadata
	Padding        []byte
}
