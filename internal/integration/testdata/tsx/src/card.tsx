type Props = { amount: number }; //# def type Props

function Badge(props: Props) { //# def function Badge; ref Props
  return String(props.amount);
}

export const Card = (props: Props) => ( //# def function Card; ref Props
  <Badge amount={props.amount} /> //# ref Badge; call Card -> Badge
);

export function Screen() { //# def function Screen
  return <Card amount={3}></Card>; //# ref Card; call Screen -> Card
}
