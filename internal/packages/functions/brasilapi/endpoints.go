package brasilapi

// Shared parameter descriptions
const (
	descUF             = "State code (UF), for example SP or RJ"
	descCNPJ           = "CNPJ, digits only or formatted"
	descFipeTable      = "FIPE reference table code (defaults to the current table)"
	descVehicleType    = "Vehicle type: carros, motos or caminhoes"
	descMakerCode      = "Brand code from fipe-brands-by-type"
	descModelCode      = "Model code from fipe-models"
	descCPTECCity      = "CPTEC city code from cptec-cities-search"
	descDays           = "Number of forecast days (1 to 6)"
	descLimit          = "Maximum number of items to return"
	descOffset         = "Offset for pagination"
	descElection       = "Election id from elections-ordinary"
	descElectionYear   = "Election year"
	descMunicipality   = "Municipality code used by the TSE"
	descIBPTCode       = "Item code"
	descIBPTEx         = "Exception code (ex) of the item, when there is one"
	descHospitalCare   = "Care type, for example escorpiao, cascavel or a cancer type (see hospitals-options)"
	descHospitalVertic = "Restricts the search to one category: peconhentos, oncologia or raras"
	descTUSSCode       = "TUSS code, digits only"
	descTUSSName       = "Filter by name, accent insensitive"
)

var (
	vehicleTypes   = []string{"in=carros,motos,caminhoes"}
	hospitalVertic = []string{"in=peconhentos,oncologia,raras"}
)

// Endpoints lists every BrasilAPI endpoint exposed by the package, one function each.
// Paths follow https://brasilapi.com.br/docs (OpenAPI 1.0.0).
var Endpoints = []Endpoint{
	// Banks
	{ID: "banks-list", Path: "/banks/v1", Summary: "List all Brazilian banks"},
	{ID: "banks-get", Path: "/banks/v1/{code}", Summary: "Get a bank by its code",
		Params: []Param{pathParam("code", "int", "Bank code (COMPE), for example 1 or 237")}},

	// Exchange rates
	{ID: "exchange-currencies", Path: "/cambio/v1/moedas", Summary: "List currencies available for exchange quotes"},
	{ID: "exchange-quote", Path: "/cambio/v1/cotacao/{moeda}/{data}", Summary: "Get the BRL exchange quote for a currency on a date",
		Params: []Param{
			pathParam("moeda", "string", "Currency code: AUD, CAD, CHF, DKK, EUR, GBP, JPY, SEK or USD"),
			pathParam("data", "string", "Date in YYYY-MM-DD format (data available from 1984-11-28)"),
		}},

	// CEP
	{ID: "cep-v1", Path: "/cep/v1/{cep}", Summary: "Look up an address by CEP using several providers",
		Params: []Param{pathParam("cep", "string", "CEP with 8 digits")}},
	{ID: "cep-v2", Path: "/cep/v2/{cep}", Summary: "Look up an address by CEP with geolocation",
		Params: []Param{pathParam("cep", "string", "CEP with 8 digits")}},
	{ID: "cep-v3", Path: "/cep/v3/{cep}", Summary: "Look up an address by CEP with CEP range autocomplete",
		Params: []Param{pathParam("cep", "string", "CEP with 8 digits")}},

	// OMS
	{ID: "cid10-list", Path: "/oms/cid10/v1", Summary: "List all ICD-10 (CID-10) codes"},
	{ID: "cid10-get", Path: "/oms/cid10/v1/{code}", Summary: "Get an ICD-10 (CID-10) code",
		Params: []Param{pathParam("code", "string", "ICD-10 code, for example A00")}},

	// CNPJ and CPF
	{ID: "cnpj", Path: "/cnpj/v1/{cnpj}", Summary: "Look up a company by CNPJ",
		Params: []Param{pathParam("cnpj", "string", descCNPJ)}},
	{ID: "cpf", Path: "/cpf/v1/{cpf}", Summary: "Validate a CPF and return the region that issued it",
		Params: []Param{pathParam("cpf", "string", "CPF, digits only or formatted")}},

	// CVM brokers and funds
	{ID: "brokers-list", Path: "/cvm/corretoras/v1", Summary: "List brokers registered at CVM",
		Params: []Param{queryParam("uf", "string", false, descUF)}},
	{ID: "brokers-get", Path: "/cvm/corretoras/v1/{cnpj}", Summary: "Get a CVM broker by CNPJ",
		Params: []Param{pathParam("cnpj", "string", descCNPJ)}},
	{ID: "funds-list", Path: "/cvm/fundos/v1", Summary: "List investment funds registered at CVM",
		Params: []Param{
			queryParam("page", "int", false, "Page number"),
			queryParam("size", "int", false, "Page size (1 to 200)"),
		}},
	{ID: "funds-get", Path: "/cvm/fundos/v1/{cnpj}", Summary: "Get an investment fund registered at CVM by CNPJ",
		Params: []Param{pathParam("cnpj", "string", descCNPJ)}},

	// CPTEC weather
	{ID: "cptec-cities-list", Path: "/cptec/v1/cidade", Summary: "List all CPTEC locations"},
	{ID: "cptec-cities-search", Path: "/cptec/v1/cidade/{name}", Summary: "Search CPTEC locations by name",
		Params: []Param{pathParam("name", "string", "City name or part of it")}},
	{ID: "cptec-weather-capitals", Path: "/cptec/v1/clima/capital", Summary: "Current weather in the state capitals"},
	{ID: "cptec-weather-airport", Path: "/cptec/v1/clima/aeroporto/{airport}", Summary: "Current weather at an airport",
		Params: []Param{pathParam("airport", "string", "Airport ICAO code, for example SBGR")}},
	{ID: "cptec-forecast", Path: "/cptec/v1/clima/previsao/{cityCode}", Summary: "Weather forecast for a city",
		Params: []Param{pathParam("cityCode", "int", descCPTECCity)}},
	{ID: "cptec-forecast-days", Path: "/cptec/v1/clima/previsao/{cityCode}/{days}", Summary: "Weather forecast for a city for up to 6 days",
		Params: []Param{pathParam("cityCode", "int", descCPTECCity), pathParam("days", "int", descDays)}},
	{ID: "cptec-forecast-coordinates", Path: "/cptec/v1/clima/previsao/semana/{lat}/{long}", Summary: "Weekly weather forecast for a latitude and longitude",
		Params: []Param{pathParam("lat", "float64", "Latitude"), pathParam("long", "float64", "Longitude")}},
	{ID: "cptec-waves", Path: "/cptec/v1/ondas/{cityCode}", Summary: "Ocean forecast for a coastal city",
		Params: []Param{pathParam("cityCode", "int", descCPTECCity)}},
	{ID: "cptec-waves-days", Path: "/cptec/v1/ondas/{cityCode}/{days}", Summary: "Ocean forecast for a coastal city for up to 6 days",
		Params: []Param{pathParam("cityCode", "int", descCPTECCity), pathParam("days", "int", descDays)}},

	// DDD
	{ID: "ddd-list", Path: "/ddd/v1", Summary: "List all DDD area codes with their states"},
	{ID: "ddd-get", Path: "/ddd/v1/{ddd}", Summary: "Get the state and cities of a DDD area code",
		Params: []Param{pathParam("ddd", "int", "DDD area code, for example 11")}},
	{ID: "ddd-by-uf", Path: "/ddd/uf/v1/{uf}", Summary: "List the DDD area codes of a state with their cities",
		Params: []Param{pathParam("uf", "string", descUF)}},
	{ID: "ddd-get-v2", Path: "/ddd/v2/{ddd}", Summary: "Get the states and cities of a DDD area code",
		Params: []Param{pathParam("ddd", "int", "DDD area code, for example 11")}},

	// Business days
	{ID: "business-days", Path: "/diasuteis/v1", Summary: "List business days between two dates",
		Params: []Param{
			queryParam("dataInicial", "string", true, "Start date in YYYY-MM-DD format"),
			queryParam("dataFinal", "string", true, "End date in YYYY-MM-DD format"),
			queryParam("incluirFeriadosNacionais", "bool", false, "Whether national holidays count as non business days"),
		}},

	// Elections
	{ID: "elections-candidacies", Path: "/eleicoes/candidaturas", Summary: "List candidacies by municipality, position and election",
		Params: []Param{
			queryParam("election", "string", true, descElection),
			queryParam("year", "string", true, descElectionYear),
			queryParam("municipality", "string", true, descMunicipality),
			queryParam("position", "string", true, "Position code from elections-positions"),
		}},
	{ID: "elections-candidate", Path: "/eleicoes/candidaturas/{candidato}", Summary: "Get the full details of a candidate",
		Params: []Param{
			pathParam("candidato", "string", "Candidate id"),
			queryParam("election", "string", true, descElection),
			queryParam("year", "string", true, descElectionYear),
			queryParam("municipality", "string", true, descMunicipality),
		}},
	{ID: "elections-years", Path: "/eleicoes/anos-eleitorais", Summary: "List the available election years"},
	{ID: "elections-positions", Path: "/eleicoes/cargos-por-municipio", Summary: "List the positions available in a municipality",
		Params: []Param{
			queryParam("election", "string", true, descElection),
			queryParam("municipality", "string", true, descMunicipality),
		}},
	{ID: "elections-ordinary", Path: "/eleicoes/ordinarias", Summary: "List the ordinary elections in the TSE data"},

	// FIPE
	{ID: "fipe-brands", Path: "/fipe/marcas/v1", Summary: "List vehicle brands of all vehicle types",
		Params: []Param{queryParam("tabela_referencia", "int", false, descFipeTable)}},
	{ID: "fipe-brands-by-type", Path: "/fipe/marcas/v1/{vehicleType}", Summary: "List vehicle brands of a vehicle type",
		Params: []Param{
			pathParam("vehicleType", "string", descVehicleType, vehicleTypes...),
			queryParam("tabela_referencia", "int", false, descFipeTable),
		}},
	{ID: "fipe-price", Path: "/fipe/preco/v1/{fipeCode}", Summary: "Get vehicle prices by FIPE code",
		Params: []Param{
			pathParam("fipeCode", "string", "FIPE code, for example 001004-9"),
			queryParam("tabela_referencia", "int", false, descFipeTable),
		}},
	{ID: "fipe-tables", Path: "/fipe/tabelas/v1", Summary: "List FIPE reference tables"},
	{ID: "fipe-models", Path: "/fipe/veiculos/v1/{vehicleType}/{makerCode}", Summary: "List the models of a brand and vehicle type",
		Params: []Param{
			pathParam("vehicleType", "string", descVehicleType, vehicleTypes...),
			pathParam("makerCode", "int", descMakerCode),
			queryParam("tabela_referencia", "int", false, descFipeTable),
		}},
	{ID: "fipe-years", Path: "/fipe/anos/v1/{vehicleType}/{makerCode}/{modelCode}", Summary: "List years and fuels available for a model",
		Params: []Param{
			pathParam("vehicleType", "string", descVehicleType, vehicleTypes...),
			pathParam("makerCode", "int", descMakerCode),
			pathParam("modelCode", "int", descModelCode),
			queryParam("tabela_referencia", "int", false, descFipeTable),
		}},
	{ID: "fipe-details", Path: "/fipe/detalhes/v1/{vehicleType}/{makerCode}/{modelCode}/{yearCode}", Summary: "Get the price and FIPE code of a vehicle by brand, model and year",
		Params: []Param{
			pathParam("vehicleType", "string", descVehicleType, vehicleTypes...),
			pathParam("makerCode", "int", descMakerCode),
			pathParam("modelCode", "int", descModelCode),
			pathParam("yearCode", "string", "Year code from fipe-years, for example 2014-1"),
			queryParam("tabela_referencia", "int", false, descFipeTable),
		}},

	// Geolocation
	{ID: "geolocation", Path: "/geolocation/v1", Summary: "Get the city and country of a latitude and longitude",
		Params: []Param{
			queryParam("latitude", "string", true, "Latitude"),
			queryParam("longitude", "string", true, "Longitude"),
		}},

	// Holidays
	{ID: "holidays", Path: "/feriados/v1/{ano}", Summary: "List national holidays of a year",
		Params: []Param{
			pathParam("ano", "int", "Year, for example 2026"),
			queryParam("uf", "string", false, "State code (UF) to include state holidays"),
		}},

	// Hospitals
	{ID: "hospitals-search", Path: "/hospitais/v1", Summary: "Search hospitals qualified for venomous animal care, oncology or rare diseases",
		Params: []Param{
			queryParam("vertical", "string", false, descHospitalVertic, hospitalVertic...),
			queryParam("uf", "string", false, descUF),
			queryParam("municipio", "string", false, "Municipality name, partial match"),
			queryParam("atendimento", "string", false, descHospitalCare),
			queryParam("q", "string", false, "Free text search by name or address"),
			queryParam("limit", "int", false, descLimit),
			queryParam("offset", "int", false, descOffset),
		}},
	{ID: "hospitals-nearby", Path: "/hospitais/v1/proximos", Summary: "Find the nearest qualified hospitals from a CEP, coordinates or municipality",
		Params: []Param{
			queryParam("cep", "string", false, "Origin CEP"),
			queryParam("latitude", "float64", false, "Origin latitude, used with longitude"),
			queryParam("longitude", "float64", false, "Origin longitude, used with latitude"),
			queryParam("municipio", "string", false, "Origin municipality, used with uf"),
			queryParam("uf", "string", false, "Origin state code, used with municipio"),
			queryParam("raio_km", "float64", false, "Search radius in kilometers"),
			queryParam("vertical", "string", false, descHospitalVertic, hospitalVertic...),
			queryParam("atendimento", "string", false, descHospitalCare),
			queryParam("limit", "int", false, descLimit),
			queryParam("offset", "int", false, descOffset),
		}},
	{ID: "hospitals-options", Path: "/hospitais/v1/opcoes", Summary: "List the antivenoms and oncology and rare disease qualifications that can be searched"},
	{ID: "hospitals-ciatox", Path: "/hospitais/v1/ciatox", Summary: "List CIATOX toxicology information centers",
		Params: []Param{queryParam("uf", "string", false, descUF)}},
	{ID: "hospitals-by-cnes", Path: "/hospitais/v1/cnes/{cnes}", Summary: "Get hospitals by CNES establishment code",
		Params: []Param{pathParam("cnes", "string", "CNES establishment code")}},
	{ID: "hospitals-states", Path: "/hospitais/v1/estados", Summary: "Hospital totals and data freshness by state"},

	// IBGE
	{ID: "ibge-municipalities", Path: "/ibge/municipios/v1/{uf}", Summary: "List the municipalities of a state",
		Params: []Param{
			pathParam("uf", "string", descUF),
			queryParam("providers", "string", false, "Comma separated providers: dados-abertos-br, gov, wikipedia"),
		}},
	{ID: "ibge-states-list", Path: "/ibge/uf/v1", Summary: "List all Brazilian states"},
	{ID: "ibge-states-get", Path: "/ibge/uf/v1/{code}", Summary: "Get a state by code or abbreviation",
		Params: []Param{pathParam("code", "string", "State IBGE code or abbreviation, for example 35 or SP")}},
	{ID: "ibge-states-by-region", Path: "/ibge/uf/v1/regiao/{regionCode}", Summary: "List the states of a region",
		Params: []Param{pathParam("regionCode", "int", "Region IBGE code, 1 to 5")}},
	{ID: "ibge-regions-list", Path: "/ibge/regioes/v1", Summary: "List the regions of Brazil"},
	{ID: "ibge-regions-get", Path: "/ibge/regioes/v1/{regionCode}", Summary: "Get a region by code or abbreviation",
		Params: []Param{pathParam("regionCode", "string", "Region IBGE code or abbreviation, for example 3 or SE")}},
	{ID: "ibge-cnae-classes", Path: "/ibge/cnae/v1/classes", Summary: "List CNAE classes"},
	{ID: "ibge-cnae-class", Path: "/ibge/cnae/v1/classes/{classe}", Summary: "Get CNAE classes by class code",
		Params: []Param{pathParam("classe", "string", "CNAE class code")}},
	{ID: "ibge-cnae-division", Path: "/ibge/cnae/v1/divisoes/{divisao}", Summary: "List CNAE classes of a division",
		Params: []Param{pathParam("divisao", "string", "CNAE division code")}},
	{ID: "ibge-cnae-group", Path: "/ibge/cnae/v1/grupos/{grupo}", Summary: "List CNAE classes of a group",
		Params: []Param{pathParam("grupo", "string", "CNAE group code")}},

	// IBPT tax rates
	{ID: "ibpt-version", Path: "/ibpt/versao/v1", Summary: "Get the current IBPT table version"},
	{ID: "ibpt-ncm-list", Path: "/ibpt/ncm/v1/{uf}", Summary: "List IBPT tax rates of every NCM in a state",
		Params: []Param{pathParam("uf", "string", descUF)}},
	{ID: "ibpt-ncm-get", Path: "/ibpt/ncm/v1/{uf}/{codigo}", Summary: "Get IBPT tax rates of an NCM in a state",
		Params: []Param{pathParam("uf", "string", descUF), pathParam("codigo", "string", descIBPTCode), queryParam("ex", "string", false, descIBPTEx)}},
	{ID: "ibpt-nbs-list", Path: "/ibpt/nbs/v1/{uf}", Summary: "List IBPT tax rates of every NBS in a state",
		Params: []Param{pathParam("uf", "string", descUF)}},
	{ID: "ibpt-nbs-get", Path: "/ibpt/nbs/v1/{uf}/{codigo}", Summary: "Get IBPT tax rates of an NBS in a state",
		Params: []Param{pathParam("uf", "string", descUF), pathParam("codigo", "string", descIBPTCode), queryParam("ex", "string", false, descIBPTEx)}},
	{ID: "ibpt-lc116-list", Path: "/ibpt/lc116/v1/{uf}", Summary: "List IBPT tax rates of every LC 116 service in a state",
		Params: []Param{pathParam("uf", "string", descUF)}},
	{ID: "ibpt-lc116-get", Path: "/ibpt/lc116/v1/{uf}/{codigo}", Summary: "Get IBPT tax rates of an LC 116 service in a state",
		Params: []Param{pathParam("uf", "string", descUF), pathParam("codigo", "string", descIBPTCode), queryParam("ex", "string", false, descIBPTEx)}},

	// Indexes
	{ID: "igpm-list", Path: "/indices/igpm/v1", Summary: "List IGP-M index values"},
	{ID: "igpm-latest", Path: "/indices/igpm/v1/ultimos", Summary: "List the latest IGP-M index values",
		Params: []Param{queryParam("limit", "int", true, "Number of latest values")}},
	{ID: "igpm-range", Path: "/indices/igpm/v1/intervalo", Summary: "List IGP-M index values between two dates",
		Params: []Param{
			queryParam("initial_date", "string", true, "Start date in YYYY-MM-DD format"),
			queryParam("final_date", "string", true, "End date in YYYY-MM-DD format"),
		}},

	// ISBN
	{ID: "isbn", Path: "/isbn/v1/{isbn}", Summary: "Get book information by ISBN",
		Params: []Param{
			pathParam("isbn", "string", "ISBN with 10 or 13 digits, with or without dashes"),
			queryParam("providers", "string", false, "Comma separated providers (all when empty)"),
		}},

	// NCM
	{ID: "ncm-list", Path: "/ncm/v1", Summary: "List all NCM codes"},
	{ID: "ncm-search", Path: "/ncm/v1", Summary: "Search NCM codes by partial code or description",
		Params: []Param{queryParam("search", "string", true, "Partial code or words of the description")}},
	{ID: "ncm-get", Path: "/ncm/v1/{code}", Summary: "Get an NCM by code",
		Params: []Param{pathParam("code", "string", "NCM code")}},

	// PIX
	{ID: "pix-participants", Path: "/pix/v1/participants", Summary: "List PIX participants of the current or last business day"},

	// Registro.br
	{ID: "registrobr-domain", Path: "/registrobr/v1/{domain}", Summary: "Check the status of a .br domain",
		Params: []Param{pathParam("domain", "string", "Domain name, for example brasilapi.com.br")}},

	// Solar incidence
	{ID: "solar-incidence", Path: "/solar/v1", Summary: "Get solar incidence for a location",
		Params: []Param{queryParam("location", "string", true, "State, city, municipality or CEP")}},

	// Status
	{ID: "status", Path: "/status/v1", Summary: "Get the BrasilAPI status"},

	// Interest rates
	{ID: "rates-list", Path: "/taxas/v1", Summary: "List interest rates and official indexes (Selic, CDI, IPCA)"},
	{ID: "rates-get", Path: "/taxas/v1/{sigla}", Summary: "Get an interest rate or index by name",
		Params: []Param{pathParam("sigla", "string", "Rate name, for example SELIC, CDI or IPCA")}},

	// B3 tickers
	{ID: "b3-stocks", Path: "/tickers/b3/acoes/v1", Summary: "List the tickers of companies listed on B3"},
	{ID: "b3-funds", Path: "/tickers/b3/fundos/v1/{typeFund}", Summary: "List the tickers of investment funds listed on B3",
		Params: []Param{pathParam("typeFund", "string", "Fund type: FII, SETORIAL, FIAGRO-FII, FIAGRO-FIDC, FIAGRO-FIP, FIP or FIA",
			"in=FII,SETORIAL,FIAGRO-FII,FIAGRO-FIDC,FIAGRO-FIP,FIP,FIA")}},

	// TUSS
	{ID: "tuss-list", Path: "/tuss/v1", Summary: "List TUSS health terms, filtered by name or code",
		Params: []Param{
			queryParam("name", "string", false, descTUSSName),
			queryParam("tuss", "string", false, descTUSSCode),
			queryParam("limit", "int", false, descLimit),
			queryParam("offset", "int", false, descOffset),
		}},
	{ID: "tuss-get", Path: "/tuss/v1/{tuss}", Summary: "Get a TUSS health term by code",
		Params: []Param{pathParam("tuss", "string", descTUSSCode)}},
	{ID: "tuss-search", Path: "/tuss/v1/search", Summary: "Advanced search of TUSS health terms",
		Params: []Param{
			queryParam("q", "string", false, "Free search: digits match the TUSS code, text matches the name"),
			queryParam("name", "string", false, descTUSSName),
			queryParam("tuss", "string", false, descTUSSCode),
			queryParam("match", "string", false, "Match mode: prefix or exact", "in=prefix,exact"),
			queryParam("sort", "string", false, "Sort field: tuss or name", "in=tuss,name"),
			queryParam("order", "string", false, "Sort order: asc or desc", "in=asc,desc"),
			queryParam("fields", "string", false, "Comma separated fields to return, for example tuss,name"),
			queryParam("limit", "int", false, descLimit),
			queryParam("offset", "int", false, descOffset),
		}},
	{ID: "tuss-autocomplete", Path: "/tuss/v1/autocomplete", Summary: "Autocomplete TUSS health terms",
		Params: []Param{
			queryParam("q", "string", false, "Free search: digits match the TUSS code, text matches the name"),
			queryParam("name", "string", false, descTUSSName),
			queryParam("tuss", "string", false, descTUSSCode),
			queryParam("limit", "int", false, descLimit),
		}},

	// Universities
	{ID: "universities-list", Path: "/universities/v1", Summary: "List Brazilian universities"},
	{ID: "universities-get", Path: "/universities/v1/{id}", Summary: "Get a university by id",
		Params: []Param{pathParam("id", "int", "University id")}},
}
