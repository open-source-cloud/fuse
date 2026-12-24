package fiscal

import (
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
)

// Names of the layouts in the output.
const (
	layoutNFe     = "nfe"
	layoutNFSe    = "nfse-nacional"
	layoutABRASF  = "abrasf"
	layoutUnknown = "unknown"
)

// Values of status in the output.
const (
	statusAuthorized = "authorized"
	statusCanceled   = "canceled"
	statusDenied     = "denied"
	statusUnknown    = "unknown"
)

const (
	kindNFe  = "nfe"
	kindNFCe = "nfce"
	kindNFSe = "nfse"
)

var (
	// ErrUnknownLayout is returned when the file is none of the layouts the package reads.
	ErrUnknownLayout = errors.New("unknown layout: the file is not an NF-e, an NFC-e, a national NFS-e or an ABRASF NFS-e")
	// ErrEvent is returned for the XML of an event, such as a cancellation.
	ErrEvent = errors.New("the file is an event of a note, such as a cancellation, not a note")
)

var eventElements = []string{"infEvento", "infPedReg"}

// readNotes reads every note of a file in a known layout.
func readNotes(root *element) (string, []any, error) {
	var notes []any
	if found := root.descendants("infNFe"); len(found) > 0 {
		protocols := root.descendants("infProt")
		for _, inf := range found {
			notes = append(notes, readNFe(inf, protocols))
		}
		return layoutNFe, notes, nil
	}
	if found := root.descendants("infNFSe"); len(found) > 0 {
		for _, inf := range found {
			notes = append(notes, readNFSe(inf))
		}
		return layoutNFSe, notes, nil
	}
	if found := readABRASF(root); len(found) > 0 {
		return layoutABRASF, found, nil
	}
	for _, name := range eventElements {
		if len(root.descendants(name)) > 0 {
			return "", nil, ErrEvent
		}
	}
	return "", nil, ErrUnknownLayout
}

// ---- NF-e and NFC-e 4.00

var nfeRules = slices.Concat([]rule{
	at("number", text, "ide/nNF"),
	at("series", text, "ide/serie"),
	at("issuedAt", date, "ide/dhEmi"),
	at("movedAt", date, "ide/dhSaiEnt"),
	at("operation", text, "ide/natOp"),
	at("purposeCode", text, "ide/finNFe"),
	at("issuer.taxRegimeCode", text, "emit/CRT"),
	at("totals.products", decimal, "total/ICMSTot/vProd"),
	at("totals.services", decimal, "total/ISSQNtot/vServ"),
	at("totals.discount", decimal, "total/ICMSTot/vDesc"),
	at("totals.freight", decimal, "total/ICMSTot/vFrete"),
	at("totals.insurance", decimal, "total/ICMSTot/vSeg"),
	at("totals.other", decimal, "total/ICMSTot/vOutro"),
	at("totals.total", decimal, "total/ICMSTot/vNF"),
	at("totals.totalWithReformTaxes", decimal, "total/vNFTot"),
	at("taxes.icms.base", decimal, "total/ICMSTot/vBC"),
	at("taxes.icms.amount", decimal, "total/ICMSTot/vICMS"),
	at("taxes.icmsSt.base", decimal, "total/ICMSTot/vBCST"),
	at("taxes.icmsSt.amount", decimal, "total/ICMSTot/vST"),
	at("taxes.fcp.amount", decimal, "total/ICMSTot/vFCP"),
	at("taxes.ii.amount", decimal, "total/ICMSTot/vII"),
	at("taxes.ipi.amount", decimal, "total/ICMSTot/vIPI"),
	at("taxes.pis.amount", decimal, "total/ICMSTot/vPIS"),
	at("taxes.cofins.amount", decimal, "total/ICMSTot/vCOFINS"),
	at("taxes.iss.base", decimal, "total/ISSQNtot/vBC"),
	at("taxes.iss.amount", decimal, "total/ISSQNtot/vISS"),
	at("taxes.is.amount", decimal, "total/ISTot/vIS"),
	at("taxes.ibs.base", decimal, "total/IBSCBSTot/vBCIBSCBS"),
	at("taxes.ibs.stateAmount", decimal, "total/IBSCBSTot/gIBS/gIBSUF/vIBSUF"),
	at("taxes.ibs.cityAmount", decimal, "total/IBSCBSTot/gIBS/gIBSMun/vIBSMun"),
	at("taxes.ibs.amount", decimal, "total/IBSCBSTot/gIBS/vIBS"),
	at("taxes.cbs.base", decimal, "total/IBSCBSTot/vBCIBSCBS"),
	at("taxes.cbs.amount", decimal, "total/IBSCBSTot/gCBS/vCBS"),
	at("texts.additionalInfo", text, "infAdic/infCpl"),
	at("texts.taxAuthorityInfo", text, "infAdic/infAdFisco"),
}, partyRules("issuer", "emit", "enderEmit"), partyRules("recipient", "dest", "enderDest"))

func partyRules(name, party, address string) []rule {
	address = party + "/" + address
	return []rule{
		at(name+".taxId", taxID, party+"/CNPJ", party+"/CPF"),
		at(name+".foreignId", text, party+"/idEstrangeiro"),
		at(name+".name", text, party+"/xNome"),
		at(name+".tradeName", text, party+"/xFant"),
		at(name+".stateRegistration", text, party+"/IE"),
		at(name+".cityRegistration", text, party+"/IM"),
		at(name+".email", text, party+"/email"),
		at(name+".address.street", text, address+"/xLgr"),
		at(name+".address.number", text, address+"/nro"),
		at(name+".address.complement", text, address+"/xCpl"),
		at(name+".address.district", text, address+"/xBairro"),
		at(name+".address.cityCode", text, address+"/cMun"),
		at(name+".address.city", text, address+"/xMun"),
		at(name+".address.state", text, address+"/UF"),
		at(name+".address.postalCode", text, address+"/CEP"),
	}
}

var itemRules = []rule{
	at("number", text, "@nItem"),
	at("code", text, "prod/cProd"),
	at("gtin", text, "prod/cEAN"),
	at("description", text, "prod/xProd"),
	at("additionalInfo", text, "infAdProd"),
	at("ncm", text, "prod/NCM"),
	at("cest", text, "prod/CEST"),
	at("cfop", text, "prod/CFOP"),
	at("unit", text, "prod/uCom"),
	at("quantity", decimal, "prod/qCom"),
	at("unitPrice", decimal, "prod/vUnCom"),
	at("total", decimal, "prod/vProd"),
	at("discount", decimal, "prod/vDesc"),
	at("freight", decimal, "prod/vFrete"),
	at("insurance", decimal, "prod/vSeg"),
	at("other", decimal, "prod/vOutro"),
	at("totalWithReformTaxes", decimal, "vItem"),
	at("taxes.icms.origin", text, "imposto/ICMS/*/orig"),
	at("taxes.icms.cst", text, "imposto/ICMS/*/CST"),
	at("taxes.icms.csosn", text, "imposto/ICMS/*/CSOSN"),
	at("taxes.icms.base", decimal, "imposto/ICMS/*/vBC"),
	at("taxes.icms.rate", decimal, "imposto/ICMS/*/pICMS"),
	at("taxes.icms.amount", decimal, "imposto/ICMS/*/vICMS"),
	at("taxes.icmsSt.base", decimal, "imposto/ICMS/*/vBCST"),
	at("taxes.icmsSt.rate", decimal, "imposto/ICMS/*/pICMSST"),
	at("taxes.icmsSt.amount", decimal, "imposto/ICMS/*/vICMSST"),
	at("taxes.ipi.cst", text, "imposto/IPI/IPITrib/CST", "imposto/IPI/IPINT/CST"),
	at("taxes.ipi.base", decimal, "imposto/IPI/IPITrib/vBC"),
	at("taxes.ipi.rate", decimal, "imposto/IPI/IPITrib/pIPI"),
	at("taxes.ipi.amount", decimal, "imposto/IPI/IPITrib/vIPI"),
	at("taxes.pis.cst", text, "imposto/PIS/*/CST"),
	at("taxes.pis.base", decimal, "imposto/PIS/*/vBC"),
	at("taxes.pis.rate", decimal, "imposto/PIS/*/pPIS"),
	at("taxes.pis.amount", decimal, "imposto/PIS/*/vPIS"),
	at("taxes.cofins.cst", text, "imposto/COFINS/*/CST"),
	at("taxes.cofins.base", decimal, "imposto/COFINS/*/vBC"),
	at("taxes.cofins.rate", decimal, "imposto/COFINS/*/pCOFINS"),
	at("taxes.cofins.amount", decimal, "imposto/COFINS/*/vCOFINS"),
	at("taxes.iss.base", decimal, "imposto/ISSQN/vBC"),
	at("taxes.iss.rate", decimal, "imposto/ISSQN/vAliq"),
	at("taxes.iss.amount", decimal, "imposto/ISSQN/vISSQN"),
	at("taxes.is.amount", decimal, "imposto/IS/vIS"),
	at("taxes.ibsCbs.cst", text, "imposto/IBSCBS/CST"),
	at("taxes.ibsCbs.classification", text, "imposto/IBSCBS/cClassTrib"),
	at("taxes.ibs.base", decimal, "imposto/IBSCBS/gIBSCBS/vBC"),
	at("taxes.ibs.stateRate", decimal, "imposto/IBSCBS/gIBSCBS/gIBSUF/pIBSUF"),
	at("taxes.ibs.stateAmount", decimal, "imposto/IBSCBS/gIBSCBS/gIBSUF/vIBSUF"),
	at("taxes.ibs.cityRate", decimal, "imposto/IBSCBS/gIBSCBS/gIBSMun/pIBSMun"),
	at("taxes.ibs.cityAmount", decimal, "imposto/IBSCBS/gIBSCBS/gIBSMun/vIBSMun"),
	at("taxes.ibs.amount", decimal, "imposto/IBSCBS/gIBSCBS/vIBS"),
	at("taxes.cbs.base", decimal, "imposto/IBSCBS/gIBSCBS/vBC"),
	at("taxes.cbs.rate", decimal, "imposto/IBSCBS/gIBSCBS/gCBS/pCBS"),
	at("taxes.cbs.amount", decimal, "imposto/IBSCBS/gIBSCBS/gCBS/vCBS"),
}

func readNFe(inf *element, protocols []*element) map[string]any {
	kind := kindNFe
	if inf.value("ide/mod") == "65" {
		kind = kindNFCe
	}
	n := newNote(kind)
	key := strings.TrimPrefix(inf.attr("Id"), "NFe")
	n.fields["accessKey"] = key
	n.fields["environment"] = environment(inf.value("ide/tpAmb"))
	n.fields["direction"] = "out"
	if inf.value("ide/tpNF") == "0" {
		n.fields["direction"] = "in"
	}
	n.read(n.fields, inf, "", nfeRules)
	n.readStatus(key, protocols)
	n.fields["items"] = n.readList(inf.all("det"), "items", itemRules)
	n.fields["payments"] = n.readList(inf.all("pag/detPag"), "payments", []rule{
		at("methodCode", text, "tPag"), at("amount", decimal, "vPag"), at("date", date, "dPag"),
	})
	n.fields["installments"] = n.readList(inf.all("cobr/dup"), "installments", []rule{
		at("number", text, "nDup"), at("dueDate", date, "dVenc"), at("amount", decimal, "vDup"),
	})
	n.checkKey(key, inf)
	n.checkItems(inf)
	return n.done()
}

func environment(code string) string {
	if code == "1" {
		return "production"
	}
	return "test"
}

func (n *note) readList(elements []*element, name string, rules []rule) []any {
	list := make([]any, 0, len(elements))
	for i, e := range elements {
		entry := map[string]any{}
		n.read(entry, e, fmt.Sprintf("%s[%d].", name, i), rules)
		list = append(list, entry)
	}
	return list
}

// readStatus reads the answer of the tax authority that belongs to the note.
func (n *note) readStatus(key string, protocols []*element) {
	n.fields["status"] = statusUnknown
	for _, p := range protocols {
		if p.value("chNFe") != key {
			continue
		}
		switch code := p.value("cStat"); code {
		case "100", "150":
			n.fields["status"] = statusAuthorized
		case "101", "151", "155":
			n.fields["status"] = statusCanceled
		case "110", "301", "302", "303":
			n.fields["status"] = statusDenied
		}
		n.read(n.fields, p, "", []rule{
			at("protocol.number", text, "nProt"),
			at("protocol.receivedAt", date, "dhRecbto"),
			at("protocol.code", text, "cStat"),
			at("protocol.message", text, "xMotivo"),
		})
		return
	}
}

// checkKey compares the access key with its check digit and with the fields it repeats.
func (n *note) checkKey(key string, inf *element) {
	if !validKey(key) {
		n.warn("accessKey", "the check digit of the access key is wrong")
		return
	}
	if cnpj := inf.value("emit/CNPJ"); cnpj != "" && key[6:20] != cnpj {
		n.warn("accessKey", "the access key has another issuer")
	}
	if number := inf.value("ide/nNF"); strings.TrimLeft(key[25:34], "0") != strings.TrimLeft(number, "0") {
		n.warn("accessKey", "the access key has another number")
	}
	if key[20:22] != inf.value("ide/mod") {
		n.warn("accessKey", "the access key has another model")
	}
}

// checkItems compares the sum of the items with the total. Rounding may differ by one cent.
func (n *note) checkItems(inf *element) {
	declared, err := toDecimal(inf.value("total/ICMSTot/vProd"))
	if err != nil {
		return
	}
	var amounts []string
	for _, item := range inf.all("det") {
		// Services are in ISSQNtot, not in vProd. indTot 0 is an item outside the total.
		if item.value("prod/indTot") != "0" && item.first("imposto/ISSQN") == nil {
			amounts = append(amounts, item.value("prod/vProd"))
		}
	}
	total := sum(amounts)
	difference := new(big.Rat).Sub(total, sum([]string{declared}))
	if difference.Abs(difference).Cmp(big.NewRat(1, 100)) > 0 {
		n.warn("totals.products", "the items add up to %s, the note says %s", total.FloatString(2), declared)
	}
}

// ---- national NFS-e

const dps = "DPS/infDPS/"

var nfseRules = slices.Concat([]rule{
	at("number", text, "nNFSe"),
	at("series", text, dps+"serie"),
	at("issuedAt", date, "dhProc"),
	at("competence", date, dps+"dCompet"),
	at("rps.number", text, dps+"nDPS"),
	at("rps.issuedAt", date, dps+"dhEmi"),
	at("service.description", text, dps+"serv/cServ/xDescServ"),
	at("service.nationalCode", text, dps+"serv/cServ/cTribNac"),
	at("service.cityServiceCode", text, dps+"serv/cServ/cTribMun"),
	at("service.nbs", text, dps+"serv/cServ/cNBS"),
	at("service.cityCode", text, dps+"serv/locPrest/cLocPrestacao"),
	at("service.city", text, "xLocPrestacao"),
	at("totals.services", decimal, dps+"valores/vServPrest/vServ"),
	at("totals.discount", decimal, dps+"valores/vDescCondIncond/vDescIncond"),
	at("totals.conditionalDiscount", decimal, dps+"valores/vDescCondIncond/vDescCond"),
	at("totals.withheld", decimal, "valores/vTotalRet"),
	at("totals.total", decimal, dps+"valores/vServPrest/vServ"),
	at("totals.net", decimal, "valores/vLiq"),
	at("totals.totalWithReformTaxes", decimal, "IBSCBS/totCIBS/vTotNF"),
	at("taxes.iss.base", decimal, "valores/vBC"),
	at("taxes.iss.rate", decimal, "valores/pAliqAplic"),
	at("taxes.iss.amount", decimal, "valores/vISSQN"),
	at("taxes.iss.withholdingCode", text, dps+"valores/trib/tribMun/tpRetISSQN"),
	at("taxes.pis.amount", decimal, dps+"valores/trib/tribFed/piscofins/vPis"),
	at("taxes.cofins.amount", decimal, dps+"valores/trib/tribFed/piscofins/vCofins"),
	at("taxes.inss.withheld", decimal, dps+"valores/trib/tribFed/vRetCP"),
	at("taxes.irrf.withheld", decimal, dps+"valores/trib/tribFed/vRetIRRF"),
	at("taxes.csll.withheld", decimal, dps+"valores/trib/tribFed/vRetCSLL"),
	at("taxes.ibsCbs.cst", text, dps+"IBSCBS/valores/trib/CST", dps+"IBSCBS/valores/trib/*/CST"),
	at("taxes.ibsCbs.classification", text, dps+"IBSCBS/valores/trib/cClassTrib", dps+"IBSCBS/valores/trib/*/cClassTrib"),
	at("taxes.ibs.base", decimal, "IBSCBS/valores/vBC"),
	at("taxes.ibs.stateAmount", decimal, "IBSCBS/totCIBS/gIBS/gIBSUFTot/vIBSUF"),
	at("taxes.ibs.cityAmount", decimal, "IBSCBS/totCIBS/gIBS/gIBSMunTot/vIBSMun"),
	at("taxes.ibs.amount", decimal, "IBSCBS/totCIBS/gIBS/vIBSTot"),
	at("taxes.cbs.base", decimal, "IBSCBS/valores/vBC"),
	at("taxes.cbs.amount", decimal, "IBSCBS/totCIBS/gCBS/vCBS"),
	at("texts.additionalInfo", text, dps+"serv/infoCompl/xInfComp"),
}, partyRules("issuer", "emit", "enderNac"), nfsePartyRules("recipient", dps+"toma"))

// nfsePartyRules covers the parties of a DPS, whose address keeps the city in a child element.
func nfsePartyRules(name, party string) []rule {
	return append(partyRules(name, party, "end"),
		at(name+".foreignId", text, party+"/NIF"),
		at(name+".address.cityCode", text, party+"/end/endNac/cMun"),
		at(name+".address.postalCode", text, party+"/end/endNac/CEP"),
	)
}

func readNFSe(inf *element) map[string]any {
	n := newNote(kindNFSe)
	n.fields["accessKey"] = strings.TrimPrefix(inf.attr("Id"), "NFS")
	n.fields["environment"] = environment(inf.value(dps + "tpAmb"))
	// The system only creates this XML for an issued note. A cancellation is a separate event.
	n.fields["status"] = statusAuthorized
	n.read(n.fields, inf, "", nfseRules)
	return n.done()
}

// ---- ABRASF, versions 1 and 2

const (
	declaration = "DeclaracaoPrestacaoServico/InfDeclaracaoPrestacaoServico/"
	servicoV1   = "Servico/"
	servicoV2   = declaration + "Servico/"
)

// service returns a rule for a field under Servico, which each ABRASF version keeps elsewhere.
func service(name string, k kind, path string) rule {
	return at(name, k, servicoV1+path, servicoV2+path)
}

var abrasfRules = slices.Concat([]rule{
	at("number", text, "Numero"),
	at("verificationCode", text, "CodigoVerificacao"),
	at("issuedAt", date, "DataEmissao"),
	at("competence", date, "Competencia", declaration+"Competencia"),
	at("rps.number", text, "IdentificacaoRps/Numero", declaration+"Rps/IdentificacaoRps/Numero"),
	at("rps.series", text, "IdentificacaoRps/Serie", declaration+"Rps/IdentificacaoRps/Serie"),
	service("service.description", text, "Discriminacao"),
	service("service.listCode", text, "ItemListaServico"),
	service("service.cityServiceCode", text, "CodigoTributacaoMunicipio"),
	service("service.nbs", text, "CodigoNbs"),
	service("service.cityCode", text, "CodigoMunicipio"),
	service("totals.services", decimal, "Valores/ValorServicos"),
	service("totals.deductions", decimal, "Valores/ValorDeducoes"),
	service("totals.discount", decimal, "Valores/DescontoIncondicionado"),
	service("totals.conditionalDiscount", decimal, "Valores/DescontoCondicionado"),
	service("totals.total", decimal, "Valores/ValorServicos"),
	at("totals.net", decimal, "ValoresNfse/ValorLiquidoNfse", servicoV1+"Valores/ValorLiquidoNfse"),
	at("taxes.iss.base", decimal, "ValoresNfse/BaseCalculo", servicoV1+"Valores/BaseCalculo"),
	at("taxes.iss.rate", decimal, "ValoresNfse/Aliquota", servicoV1+"Valores/Aliquota", servicoV2+"Valores/Aliquota"),
	at("taxes.iss.amount", decimal, "ValoresNfse/ValorIss", servicoV1+"Valores/ValorIss", servicoV2+"Valores/ValorIss"),
	at("taxes.iss.withholdingCode", text, servicoV1+"Valores/IssRetido", servicoV2+"IssRetido"),
	service("taxes.pis.amount", decimal, "Valores/ValorPis"),
	service("taxes.cofins.amount", decimal, "Valores/ValorCofins"),
	service("taxes.inss.withheld", decimal, "Valores/ValorInss"),
	service("taxes.irrf.withheld", decimal, "Valores/ValorIr"),
	service("taxes.csll.withheld", decimal, "Valores/ValorCsll"),
	at("texts.additionalInfo", text, "OutrasInformacoes"),
	at("issuer.taxId", taxID,
		"PrestadorServico/IdentificacaoPrestador/Cnpj", "PrestadorServico/IdentificacaoPrestador/CpfCnpj/*",
		declaration+"Prestador/CpfCnpj/*", declaration+"Prestador/Cnpj"),
	at("issuer.cityRegistration", text,
		"PrestadorServico/IdentificacaoPrestador/InscricaoMunicipal", declaration+"Prestador/InscricaoMunicipal"),
	at("recipient.taxId", taxID,
		"TomadorServico/IdentificacaoTomador/CpfCnpj/*", declaration+"Tomador/IdentificacaoTomador/CpfCnpj/*",
		declaration+"TomadorServico/IdentificacaoTomador/CpfCnpj/*"),
}, abrasfPartyRules("issuer", "PrestadorServico"),
	abrasfPartyRules("recipient", "TomadorServico", declaration+"Tomador", declaration+"TomadorServico"))

func abrasfPartyRules(name string, parties ...string) []rule {
	in := func(path string) []string {
		paths := make([]string, len(parties))
		for i, party := range parties {
			paths[i] = party + "/" + path
		}
		return paths
	}
	return []rule{
		at(name+".name", text, in("RazaoSocial")...),
		at(name+".tradeName", text, in("NomeFantasia")...),
		at(name+".email", text, in("Contato/Email")...),
		at(name+".address.street", text, in("Endereco/Endereco")...),
		at(name+".address.number", text, in("Endereco/Numero")...),
		at(name+".address.complement", text, in("Endereco/Complemento")...),
		at(name+".address.district", text, in("Endereco/Bairro")...),
		at(name+".address.cityCode", text, in("Endereco/CodigoMunicipio")...),
		at(name+".address.state", text, in("Endereco/Uf")...),
		at(name+".address.postalCode", text, in("Endereco/Cep")...),
	}
}

func readABRASF(root *element) []any {
	var notes []any
	containers := root.descendants("CompNfse")
	if len(containers) == 0 {
		containers = []*element{root}
	}
	for _, container := range containers {
		for _, inf := range container.descendants("InfNfse") {
			// Some cities use the name InfNfse for a layout of their own.
			if inf.value("Numero") == "" || inf.value(servicoV1+"Valores/ValorServicos", servicoV2+"Valores/ValorServicos") == "" {
				continue
			}
			n := newNote(kindNFSe)
			n.fields["status"] = statusAuthorized
			if len(container.descendants("NfseCancelamento")) > 0 {
				n.fields["status"] = statusCanceled
			}
			n.read(n.fields, inf, "", abrasfRules)
			notes = append(notes, n.done())
		}
	}
	return notes
}
