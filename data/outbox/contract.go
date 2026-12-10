package outbox

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/ifzenelse-team/gosei/events"
)

// ContractFile is the file of the contract of the public events, at the
// root of the project.
const ContractFile = "events.json"

// contract prints, writes or checks the contract of the public events
// (events.Contract): "events contract [--write|--check] [file]".
func (o *Outbox) contract(out io.Writer, args []string) error {
	fs := flag.NewFlagSet("events contract", flag.ContinueOnError)
	fs.SetOutput(out)
	write := fs.Bool("write", false, "write the contract to the file")
	check := fs.Bool("check", false, "fail when the file is not the contract of the code")
	if err := fs.Parse(args); err != nil {
		return err
	}
	file := ContractFile
	if fs.NArg() > 0 {
		file = fs.Arg(0)
	}
	if *write && *check {
		return errors.New("events contract: --write or --check, not both")
	}
	if o.broker == nil || len(o.public) == 0 {
		if *check {
			if _, err := os.Stat(file); err == nil {
				return fmt.Errorf("events contract: the application publishes no event to a broker, and %s says it does; remove it, or list the public events in main.go", file)
			}
			fmt.Fprintln(out, "the application publishes no event to a broker: no contract")
			return nil
		}
		return errors.New("events contract: the application publishes no event to a broker; list its public events in main.go, outbox.WithBroker(broker, orders.Created{}, …)")
	}
	contract, err := events.Contract(o.app, o.public...)
	if err != nil {
		return err
	}
	if !*write && !*check {
		_, err := out.Write(contract)
		return err
	}
	committed, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("events contract: %w", err)
	}
	exists := err == nil
	if *check {
		switch {
		case !exists:
			return fmt.Errorf("events contract: %s does not exist; write it with gosei events contract --write and commit it", file)
		case !bytes.Equal(committed, contract):
			if err := events.CompareContracts(committed, contract); err != nil {
				return fmt.Errorf("events contract: %s is not what the code publishes, and the code %s", file, unwrapPrefix(err))
			}
			return fmt.Errorf("events contract: %s is not what the code publishes; write it with gosei events contract --write and commit it", file)
		}
		fmt.Fprintf(out, "%s is the contract of the code\n", file)
		return nil
	}
	if exists {
		if bytes.Equal(committed, contract) {
			fmt.Fprintf(out, "%s is the contract of the code already\n", file)
			return nil
		}
		if err := events.CompareContracts(committed, contract); err != nil {
			return fmt.Errorf("events contract: %s is not written: the code %s\n"+
				"A public event only gains fields; publish the change under a new event name (orders.created.v2) next to the old one. "+
				"To break the contract all the same, remove %s and write it again", file, unwrapPrefix(err), file)
		}
	}
	if err := os.WriteFile(file, contract, 0o644); err != nil {
		return fmt.Errorf("events contract: %w", err)
	}
	fmt.Fprintf(out, "wrote %s: commit it, and give a copy to the services that consume the events\n", file)
	return nil
}

// unwrapPrefix turns "events: the change breaks …" into "breaks …".
func unwrapPrefix(err error) string {
	const prefix = "events: the change "
	msg := err.Error()
	if len(msg) > len(prefix) && msg[:len(prefix)] == prefix {
		return msg[len(prefix):]
	}
	return msg
}
