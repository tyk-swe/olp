package inference

import (
	"encoding/json"
	"errors"
)

type A2ANumericID json.Number

func (id A2ANumericID) MarshalJSON() ([]byte, error) {
	return json.Marshal(json.Number(id))
}

func (id *A2ANumericID) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		return errors.New("A2A numeric ID must be a JSON number")
	}
	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		return err
	}
	*id = A2ANumericID(number)
	return nil
}
