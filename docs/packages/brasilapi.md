# BrasilAPI package

`fuse/pkg/brasilapi` is a built-in package with one function per endpoint of
[BrasilAPI](https://brasilapi.com.br/docs), a free public API for Brazilian data: CEP,
CNPJ, banks, holidays, DDD, FIPE, IBGE, interest and exchange rates, NCM, PIX
participants, registro.br and more.

Functions call `https://brasilapi.com.br/api` directly with Go's `net/http`. No API key
is needed.

## Inputs and outputs

Every function takes the parameters of its endpoint, named as in the BrasilAPI docs.
Path parameters are required. Numbers and booleans are accepted and sent as text, so a
CEP or a year can be mapped from a numeric flow value. Every function also takes an
optional `timeout` in seconds (default 10).

On success the output has:

| Field | Type | Description |
|-------|------|-------------|
| `data` | any | JSON response body, an object or a list depending on the endpoint |
| `status` | int | HTTP status code |

When BrasilAPI answers with a status outside 2xx, cannot be reached, or a required
parameter is empty, the function fails with `error` (BrasilAPI's own message when it sends
one), `status` and `data`, so `onError` edges and retries apply as usual.

## Example

```json
{
  "id": "lookup-cep",
  "function": "fuse/pkg/brasilapi/cep-v2"
}
```

with an edge input `{ "source": "schema", "value": "01001000", "mapTo": "cep" }`, then
read `lookup-cep.data.city` downstream. A full workflow is in
[`examples/workflows/brasilapi-cep-example.json`](../../examples/workflows/brasilapi-cep-example.json).

## Functions

Full id: `fuse/pkg/brasilapi/<function>`.

| Function | Endpoint | Parameters | Description |
|----------|----------|------------|-------------|
| `banks-list` | `GET /banks/v1` | none | List all Brazilian banks |
| `banks-get` | `GET /banks/v1/{code}` | `code` | Get a bank by its code |
| `exchange-currencies` | `GET /cambio/v1/moedas` | none | List currencies available for exchange quotes |
| `exchange-quote` | `GET /cambio/v1/cotacao/{moeda}/{data}` | `moeda`, `data` | Get the BRL exchange quote for a currency on a date |
| `cep-v1` | `GET /cep/v1/{cep}` | `cep` | Look up an address by CEP using several providers |
| `cep-v2` | `GET /cep/v2/{cep}` | `cep` | Look up an address by CEP with geolocation |
| `cep-v3` | `GET /cep/v3/{cep}` | `cep` | Look up an address by CEP with CEP range autocomplete |
| `cid10-list` | `GET /oms/cid10/v1` | none | List all ICD-10 (CID-10) codes |
| `cid10-get` | `GET /oms/cid10/v1/{code}` | `code` | Get an ICD-10 (CID-10) code |
| `cnpj` | `GET /cnpj/v1/{cnpj}` | `cnpj` | Look up a company by CNPJ |
| `cpf` | `GET /cpf/v1/{cpf}` | `cpf` | Validate a CPF and return the region that issued it |
| `brokers-list` | `GET /cvm/corretoras/v1` | `uf` (optional) | List brokers registered at CVM |
| `brokers-get` | `GET /cvm/corretoras/v1/{cnpj}` | `cnpj` | Get a CVM broker by CNPJ |
| `funds-list` | `GET /cvm/fundos/v1` | `page` (optional), `size` (optional) | List investment funds registered at CVM |
| `funds-get` | `GET /cvm/fundos/v1/{cnpj}` | `cnpj` | Get an investment fund registered at CVM by CNPJ |
| `cptec-cities-list` | `GET /cptec/v1/cidade` | none | List all CPTEC locations |
| `cptec-cities-search` | `GET /cptec/v1/cidade/{name}` | `name` | Search CPTEC locations by name |
| `cptec-weather-capitals` | `GET /cptec/v1/clima/capital` | none | Current weather in the state capitals |
| `cptec-weather-airport` | `GET /cptec/v1/clima/aeroporto/{airport}` | `airport` | Current weather at an airport |
| `cptec-forecast` | `GET /cptec/v1/clima/previsao/{cityCode}` | `cityCode` | Weather forecast for a city |
| `cptec-forecast-days` | `GET /cptec/v1/clima/previsao/{cityCode}/{days}` | `cityCode`, `days` | Weather forecast for a city for up to 6 days |
| `cptec-forecast-coordinates` | `GET /cptec/v1/clima/previsao/semana/{lat}/{long}` | `lat`, `long` | Weekly weather forecast for a latitude and longitude |
| `cptec-waves` | `GET /cptec/v1/ondas/{cityCode}` | `cityCode` | Ocean forecast for a coastal city |
| `cptec-waves-days` | `GET /cptec/v1/ondas/{cityCode}/{days}` | `cityCode`, `days` | Ocean forecast for a coastal city for up to 6 days |
| `ddd-list` | `GET /ddd/v1` | none | List all DDD area codes with their states |
| `ddd-get` | `GET /ddd/v1/{ddd}` | `ddd` | Get the state and cities of a DDD area code |
| `ddd-by-uf` | `GET /ddd/uf/v1/{uf}` | `uf` | List the DDD area codes of a state with their cities |
| `ddd-get-v2` | `GET /ddd/v2/{ddd}` | `ddd` | Get the states and cities of a DDD area code |
| `business-days` | `GET /diasuteis/v1` | `dataInicial`, `dataFinal`, `incluirFeriadosNacionais` (optional) | List business days between two dates |
| `elections-candidacies` | `GET /eleicoes/candidaturas` | `election`, `year`, `municipality`, `position` | List candidacies by municipality, position and election |
| `elections-candidate` | `GET /eleicoes/candidaturas/{candidato}` | `candidato`, `election`, `year`, `municipality` | Get the full details of a candidate |
| `elections-years` | `GET /eleicoes/anos-eleitorais` | none | List the available election years |
| `elections-positions` | `GET /eleicoes/cargos-por-municipio` | `election`, `municipality` | List the positions available in a municipality |
| `elections-ordinary` | `GET /eleicoes/ordinarias` | none | List the ordinary elections in the TSE data |
| `fipe-brands` | `GET /fipe/marcas/v1` | `tabela_referencia` (optional) | List vehicle brands of all vehicle types |
| `fipe-brands-by-type` | `GET /fipe/marcas/v1/{vehicleType}` | `vehicleType`, `tabela_referencia` (optional) | List vehicle brands of a vehicle type |
| `fipe-price` | `GET /fipe/preco/v1/{fipeCode}` | `fipeCode`, `tabela_referencia` (optional) | Get vehicle prices by FIPE code |
| `fipe-tables` | `GET /fipe/tabelas/v1` | none | List FIPE reference tables |
| `fipe-models` | `GET /fipe/veiculos/v1/{vehicleType}/{makerCode}` | `vehicleType`, `makerCode`, `tabela_referencia` (optional) | List the models of a brand and vehicle type |
| `fipe-years` | `GET /fipe/anos/v1/{vehicleType}/{makerCode}/{modelCode}` | `vehicleType`, `makerCode`, `modelCode`, `tabela_referencia` (optional) | List years and fuels available for a model |
| `fipe-details` | `GET /fipe/detalhes/v1/{vehicleType}/{makerCode}/{modelCode}/{yearCode}` | `vehicleType`, `makerCode`, `modelCode`, `yearCode`, `tabela_referencia` (optional) | Get the price and FIPE code of a vehicle by brand, model and year |
| `geolocation` | `GET /geolocation/v1` | `latitude`, `longitude` | Get the city and country of a latitude and longitude |
| `holidays` | `GET /feriados/v1/{ano}` | `ano`, `uf` (optional) | List national holidays of a year |
| `hospitals-search` | `GET /hospitais/v1` | `vertical` (optional), `uf` (optional), `municipio` (optional), `atendimento` (optional), `q` (optional), `limit` (optional), `offset` (optional) | Search hospitals qualified for venomous animal care, oncology or rare diseases |
| `hospitals-nearby` | `GET /hospitais/v1/proximos` | `cep` (optional), `latitude` (optional), `longitude` (optional), `municipio` (optional), `uf` (optional), `raio_km` (optional), `vertical` (optional), `atendimento` (optional), `limit` (optional), `offset` (optional) | Find the nearest qualified hospitals from a CEP, coordinates or municipality |
| `hospitals-options` | `GET /hospitais/v1/opcoes` | none | List the antivenoms and oncology and rare disease qualifications that can be searched |
| `hospitals-ciatox` | `GET /hospitais/v1/ciatox` | `uf` (optional) | List CIATOX toxicology information centers |
| `hospitals-by-cnes` | `GET /hospitais/v1/cnes/{cnes}` | `cnes` | Get hospitals by CNES establishment code |
| `hospitals-states` | `GET /hospitais/v1/estados` | none | Hospital totals and data freshness by state |
| `ibge-municipalities` | `GET /ibge/municipios/v1/{uf}` | `uf`, `providers` (optional) | List the municipalities of a state |
| `ibge-states-list` | `GET /ibge/uf/v1` | none | List all Brazilian states |
| `ibge-states-get` | `GET /ibge/uf/v1/{code}` | `code` | Get a state by code or abbreviation |
| `ibge-states-by-region` | `GET /ibge/uf/v1/regiao/{regionCode}` | `regionCode` | List the states of a region |
| `ibge-regions-list` | `GET /ibge/regioes/v1` | none | List the regions of Brazil |
| `ibge-regions-get` | `GET /ibge/regioes/v1/{regionCode}` | `regionCode` | Get a region by code or abbreviation |
| `ibge-cnae-classes` | `GET /ibge/cnae/v1/classes` | none | List CNAE classes |
| `ibge-cnae-class` | `GET /ibge/cnae/v1/classes/{classe}` | `classe` | Get CNAE classes by class code |
| `ibge-cnae-division` | `GET /ibge/cnae/v1/divisoes/{divisao}` | `divisao` | List CNAE classes of a division |
| `ibge-cnae-group` | `GET /ibge/cnae/v1/grupos/{grupo}` | `grupo` | List CNAE classes of a group |
| `ibpt-version` | `GET /ibpt/versao/v1` | none | Get the current IBPT table version |
| `ibpt-ncm-list` | `GET /ibpt/ncm/v1/{uf}` | `uf` | List IBPT tax rates of every NCM in a state |
| `ibpt-ncm-get` | `GET /ibpt/ncm/v1/{uf}/{codigo}` | `uf`, `codigo`, `ex` (optional) | Get IBPT tax rates of an NCM in a state |
| `ibpt-nbs-list` | `GET /ibpt/nbs/v1/{uf}` | `uf` | List IBPT tax rates of every NBS in a state |
| `ibpt-nbs-get` | `GET /ibpt/nbs/v1/{uf}/{codigo}` | `uf`, `codigo`, `ex` (optional) | Get IBPT tax rates of an NBS in a state |
| `ibpt-lc116-list` | `GET /ibpt/lc116/v1/{uf}` | `uf` | List IBPT tax rates of every LC 116 service in a state |
| `ibpt-lc116-get` | `GET /ibpt/lc116/v1/{uf}/{codigo}` | `uf`, `codigo`, `ex` (optional) | Get IBPT tax rates of an LC 116 service in a state |
| `igpm-list` | `GET /indices/igpm/v1` | none | List IGP-M index values |
| `igpm-latest` | `GET /indices/igpm/v1/ultimos` | `limit` | List the latest IGP-M index values |
| `igpm-range` | `GET /indices/igpm/v1/intervalo` | `initial_date`, `final_date` | List IGP-M index values between two dates |
| `isbn` | `GET /isbn/v1/{isbn}` | `isbn`, `providers` (optional) | Get book information by ISBN |
| `ncm-list` | `GET /ncm/v1` | none | List all NCM codes |
| `ncm-search` | `GET /ncm/v1` | `search` | Search NCM codes by partial code or description |
| `ncm-get` | `GET /ncm/v1/{code}` | `code` | Get an NCM by code |
| `pix-participants` | `GET /pix/v1/participants` | none | List PIX participants of the current or last business day |
| `registrobr-domain` | `GET /registrobr/v1/{domain}` | `domain` | Check the status of a .br domain |
| `solar-incidence` | `GET /solar/v1` | `location` | Get solar incidence for a location |
| `status` | `GET /status/v1` | none | Get the BrasilAPI status |
| `rates-list` | `GET /taxas/v1` | none | List interest rates and official indexes (Selic, CDI, IPCA) |
| `rates-get` | `GET /taxas/v1/{sigla}` | `sigla` | Get an interest rate or index by name |
| `b3-stocks` | `GET /tickers/b3/acoes/v1` | none | List the tickers of companies listed on B3 |
| `b3-funds` | `GET /tickers/b3/fundos/v1/{typeFund}` | `typeFund` | List the tickers of investment funds listed on B3 |
| `tuss-list` | `GET /tuss/v1` | `name` (optional), `tuss` (optional), `limit` (optional), `offset` (optional) | List TUSS health terms, filtered by name or code |
| `tuss-get` | `GET /tuss/v1/{tuss}` | `tuss` | Get a TUSS health term by code |
| `tuss-search` | `GET /tuss/v1/search` | `q` (optional), `name` (optional), `tuss` (optional), `match` (optional), `sort` (optional), `order` (optional), `fields` (optional), `limit` (optional), `offset` (optional) | Advanced search of TUSS health terms |
| `tuss-autocomplete` | `GET /tuss/v1/autocomplete` | `q` (optional), `name` (optional), `tuss` (optional), `limit` (optional) | Autocomplete TUSS health terms |
| `universities-list` | `GET /universities/v1` | none | List Brazilian universities |
| `universities-get` | `GET /universities/v1/{id}` | `id` | Get a university by id |
