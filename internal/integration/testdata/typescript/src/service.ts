import { Counter } from "./counter"; //# ref Counter

export function total(counter: Counter) { //# def function total; ref Counter
  return counter.read(); //# ref read; call total -> Counter.read
}

export const start = () => total(new Counter()); //# def function start; ref Counter; ref total; call start -> total
