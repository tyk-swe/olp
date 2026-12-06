use rust_decimal::Decimal;
use rust_decimal::RoundingStrategy;
use serde::Deserialize;

#[derive(Deserialize)]
struct RawLine {
    quantity: String,
    list_unit_price: String,
    contracted_unit_price: String,
}

pub fn sum_price_lines(raw: &[u8]) -> Result<(Decimal, Decimal), String> {
    let lines: Vec<RawLine> =
        serde_json::from_slice(raw).map_err(|err| format!("decode price lines: {err}"))?;
    let mut list = Decimal::ZERO;
    let mut contracted = Decimal::ZERO;
    for line in lines {
        let quantity: Decimal = line
            .quantity
            .parse()
            .map_err(|_| "price lines carry a malformed number".to_owned())?;
        let list_price: Decimal = line
            .list_unit_price
            .parse()
            .map_err(|_| "price lines carry a malformed number".to_owned())?;
        let contracted_price: Decimal = line
            .contracted_unit_price
            .parse()
            .map_err(|_| "price lines carry a malformed number".to_owned())?;
        list += quantity * list_price;
        contracted += quantity * contracted_price;
    }
    Ok((list, contracted))
}

pub fn cost_lines_kept(
    raw: Option<&[u8]>,
    list_cost: Option<&str>,
    contracted_cost: Option<&str>,
) -> Option<Vec<u8>> {
    let bytes = raw.filter(|b| !b.is_empty())?;
    let want_list: Decimal = list_cost?.parse().ok()?;
    let want_contracted: Decimal = contracted_cost?.parse().ok()?;
    let (list, contracted) = sum_price_lines(bytes).ok()?;
    if round12(list) != want_list || round12(contracted) != want_contracted {
        return None;
    }
    Some(bytes.to_vec())
}

pub fn charge_lines_kept(raw: Option<&[u8]>, charge: Option<&str>) -> Option<Vec<u8>> {
    let bytes = raw.filter(|b| !b.is_empty())?;
    let want: Decimal = charge?.parse().ok()?;
    let (_, contracted) = sum_price_lines(bytes).ok()?;
    if round12(contracted) != want {
        return None;
    }
    Some(bytes.to_vec())
}

fn round12(value: Decimal) -> Decimal {
    value.round_dp_with_strategy(12, RoundingStrategy::MidpointAwayFromZero)
}
