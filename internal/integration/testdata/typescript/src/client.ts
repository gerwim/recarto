import { count as tally } from "./api";
import { Counter } from "./counter"; //# ref Counter

export function current() { //# def function current
  return tally(new Counter()); //# ref Counter; call current -> total
}

import * as Inventory from "./counter";
export class Meter extends Inventory.Counter {} //# def class Meter; ref Counter; impl Meter of Counter
