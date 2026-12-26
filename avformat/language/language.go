// Cyril Comparon, Larbi Joubala, Resonate-MP4 2009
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

// Ported to Go from libavformat/avlanguage.c in FFmpeg 9.1.

// Package language converts the codes of languages between the different parts of the standard ISO 639.
package language

import "strings"

// Space is a set of codes.
type Space int

// These are the values of [Space].
const (
	Bibliographic Space = iota // The codes with 3 letters of ISO 639-2/B.
	Terminology                // The codes with 3 letters of ISO 639-2/T.
	Short                      // The codes with 2 letters of ISO 639-1.
)

// codes lists all languages. A row has the bibliographic code, "=" with a different terminology code, and "/" with a short
// code.
const codes = "" +
	"aar/aa abk/ab ace ach ada ady afa afh afr/af ain aka/ak akk alb=sqi/sq ale alg alt amh/am ang anp apa ara/ar arc " +
	"arg/an arm=hye/hy arn arp art arw asm/as ast ath aus ava/av ave/ae awa aym/ay aze/az bad bai bak/ba bal bam/bm " +
	"ban baq=eus/eu bas bat bej bel/be bem ben/bn ber bho bih/bh bik bin bis/bi bla bnt bos/bs bra bre/br btk bua bug " +
	"bul/bg bur=mya/my byn cad cai car cat/ca cau ceb cel cha/ch chb che/ce chg chi=zho/zh chk chm chn cho chp chr " +
	"chu/cu chv/cv chy cmc cop cor/kw cos/co cpe cpf cpp cre/cr crh crp csb cus cze=ces/cs dak dan/da dar day del den " +
	"dgr din div/dv doi dra dsb dua dum dut=nld/nl dyu dzo/dz efi egy eka elx eng/en enm epo/eo est/et ewe/ee ewo fan " +
	"fao/fo fat fij/fj fil fin/fi fiu fon fre=fra/fr frm fro frr frs fry/fy ful/ff fur gaa gay gba gem geo=kat/ka " +
	"ger=deu/de gez gil gla/gd gle/ga glg/gl glv/gv gmh goh gon gor got grb grc gre=ell/el grn/gn gsw guj/gu gwi hai " +
	"hat/ht hau/ha haw heb/he her/hz hil him hin/hi hit hmn hmo/ho hrv/hr hsb hun/hu hup iba ibo/ig ice=isl/is ido/io " +
	"iii/ii ijo iku/iu ile/ie ilo ina/ia inc ind/id ine inh ipk/ik ira iro ita/it jav/jv jbo jpn/ja jpr jrb kaa kab " +
	"kac kal/kl kam kan/kn kar kas/ks kau/kr kaw kaz/kk kbd kha khi khm/km kho kik/ki kin/rw kir/ky kmb kok kom/kv " +
	"kon/kg kor/ko kos kpe krc krl kro kru kua/kj kum kur/ku kut lad lah lam lao/lo lat/la lav/lv lez lim/li lin/ln " +
	"lit/lt lol loz ltz/lb lua lub/lu lug/lg lui lun luo lus mac=mkd/mk mad mag mah/mh mai mak mal/ml man mao=mri/mi " +
	"map mar/mr mas may=msa/ms mdf mdr men mga mic min mis mkh mlg/mg mlt/mt mnc mni mno moh mon/mn mos mul mun mus " +
	"mwl mwr myn myv nah nai nap nau/na nav/nv nbl/nr nde/nd ndo/ng nds nep/ne new nia nic niu nno/nn nob/nb nog non " +
	"nor/no nqo nso nub nwc nya/ny nym nyn nyo nzi oci/oc oji/oj ori/or orm/om osa oss/os ota oto paa pag pal pam " +
	"pan/pa pap pau peo per=fas/fa phi phn pli/pi pol/pl pon por/pt pra pro pus/ps que/qu raj rap rar roa roh/rm rom " +
	"rum=ron/ro run/rn rup rus/ru sad sag/sg sah sai sal sam san/sa sas sat scn sco sel sem sga sgn shn sid sin/si " +
	"sio sit sla slo=slk/sk slv/sl sma sme/se smi smj smn smo/sm sms sna/sn snd/sd snk sog som/so son sot/st spa/es " +
	"srd/sc srn srp/sr srr ssa ssw/ss suk sun/su sus sux swa/sw swe/sv syc syr tah/ty tai tam/ta tat/tt tel/te tem " +
	"ter tet tgk/tg tgl/tl tha/th tib=bod/bo tig tir/ti tiv tkl tlh tli tmh tog ton/to tpi tsi tsn/tn tso/ts tuk/tk " +
	"tum tup tur/tr tut tvl twi/tw tyv udm uga uig/ug ukr/uk umb und urd/ur uzb/uz vai ven/ve vie/vi vol/vo vot wak " +
	"wal war was wel=cym/cy wen wln/wa wol/wo xal xho/xh yao yap yid/yi yor/yo ypk zap zbl zen zha/za znd zul/zu zun " +
	"zxx zza"

// languages gives the three codes of a language for each of its codes. A code that does not exist is empty.
var languages = func() map[string][3]string {
	m := make(map[string][3]string)
	for row := range strings.FieldsSeq(codes) {
		row, short, _ := strings.Cut(row, "/")
		bibliographic, terminology, _ := strings.Cut(row, "=")
		names := [3]string{bibliographic, terminology, short}
		for _, name := range names {
			if name != "" {
				m[name] = names
			}
		}
	}
	// FFmpeg has these codes at the end of its table, after which old codes follow that are not in the alphabetical sequence.
	// Thus its binary search does not find them. The result must be the same here.
	for _, code := range []string{"yo", "za", "zh", "zu"} {
		delete(m, code)
	}
	return m
}()

// Convert returns the code of a language in a set of codes. The result is empty if there is no such code.
//
// Parameters:
//   - code: a code from one of the sets.
//   - space: the set for the result.
func Convert(code string, space Space) string {
	names := languages[code]
	if space == Terminology && names[Terminology] == "" {
		space = Bibliographic
	}
	return names[space]
}
