import { Counter, twice } from './counter.mjs'; //# ref Counter; ref twice

export class Scaled extends Counter { //# def class Scaled; ref Counter; impl Scaled of Counter
  total = () => twice(this.read()); //# def method Scaled.total; ref read; ref twice; call Scaled.total -> twice
}

export function* values() { //# def function values
  const counter = new Scaled(); //# ref Scaled
  yield counter.total(); //# ref total; call values -> Scaled.total
}
