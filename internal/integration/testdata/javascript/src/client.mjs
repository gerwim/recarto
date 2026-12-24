import { double } from './api.mjs';

export function score(input) { //# def function score
  return double(input); //# call score -> twice
}

import * as Inventory from "./counter.mjs";
export class Meter extends Inventory.Counter {} //# def class Meter; ref Counter; impl Meter of Counter
