// Exact browser quote for a prepared catalog revision. The service remains
// authoritative and rejects a stale product version in its transaction.
export type ChoiceOption = { id:string; name:string; price_delta_minor:string; default:boolean };
export type ChoiceGroup = { id:string; name:string; min_selections:number; max_selections:number; options:ChoiceOption[] };
export type OrderProduct = { id:string; name:string; price:string; price_minor:string; currency:string; currency_scale:number; active:boolean; version:string; choice_groups:ChoiceGroup[] };
export type Selection = { group_id:string; option_ids:string[] };
export const maxInt64 = 9223372036854775807n;
const int64 = /^-?\d{1,19}$/;

export function isOrderQuoteData(value:Record<string,unknown>): boolean {
 return typeof value.version==="string" && /^[1-9]\d{0,18}$/.test(value.version)
  && typeof value.price_minor==="string" && int64.test(value.price_minor)
  && typeof value.currency_scale==="number" && Number.isInteger(value.currency_scale) && value.currency_scale>=0 && value.currency_scale<=18
  && Array.isArray(value.choice_groups) && value.choice_groups.every(group=>
    group && typeof group.id==="string" && typeof group.name==="string" &&
    Number.isInteger(group.min_selections) && Number.isInteger(group.max_selections) &&
    group.min_selections>=0 && group.max_selections>=group.min_selections && group.max_selections>=1 && group.max_selections<=32 &&
    Array.isArray(group.options) && group.options.every((option:ChoiceOption)=>option && typeof option.id==="string" && typeof option.name==="string" && typeof option.price_delta_minor==="string" && int64.test(option.price_delta_minor) && typeof option.default==="boolean"));
}
export function initialSelections(product:OrderProduct): Selection[] {
 return product.choice_groups.map(group=>({group_id:group.id, option_ids:group.options.filter(option=>option.default).map(option=>option.id)}));
}
export function quoteLine(product:OrderProduct, selections:Selection[], quantity:string) {
 if (!/^[1-9]\d{0,18}$/.test(quantity)) return null;
 const count=BigInt(quantity);
 if(count>maxInt64) return null;
 let unit=BigInt(product.price_minor);
 for(const group of product.choice_groups){
  const selected=selections.find(item=>item.group_id===group.id);
  if(!selected||selected.option_ids.length<group.min_selections||selected.option_ids.length>group.max_selections||new Set(selected.option_ids).size!==selected.option_ids.length)return null;
  for(const id of selected.option_ids){
   const option=group.options.find(item=>item.id===id);
   if(!option)return null;
   unit+=BigInt(option.price_delta_minor);
  }
 }
 const total=unit*count;
 if(unit<0n||unit>maxInt64||total>maxInt64)return null;
 return {unit:unit.toString(),total:total.toString()};
}
