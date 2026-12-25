module Counter where -- # def module Counter

import qualified Data.List as List

type Count = Int -- # def type Counter.Count

data Reading = -- # def type Counter.Reading
    Empty -- # def constructor Counter.Reading.Empty
  | Sample Count -- # def constructor Counter.Reading.Sample; ref Count

class Reader a where -- # def trait Counter.Reader
  readValue :: a -> Count -- # def method Counter.Reader.readValue; ref Count

instance Reader Reading where -- # def impl Counter.Reading; ref Reader; impl Reading of Reader
  readValue Empty = 0 -- # def method Counter.Reading.readValue; ref Empty
  readValue (Sample n) = n -- # def method Counter.Reading.readValue; ref Sample

twice :: Count -> Count -- # ref Count; ref twice
twice n = n * 2 -- # def function Counter.twice

total :: [Reading] -> Count -- # ref Count; ref Reading; ref total
total items = twice (List.foldl' add 0 items) -- # def function Counter.total; ref twice; ref add; call total -> twice

add :: Count -> Reading -> Count -- # ref Count; ref Reading; ref add
add n item = n + readValue item -- # def function Counter.add; ref readValue; call add -> Counter.Reading.readValue
