// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.Windows.Storage.Pickers;

namespace Fleet.App.Views;

/// <summary>The group a server goes into: none, one that is there, or a new one that is named right here.</summary>
internal sealed partial class GroupField : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly ComboBox list;
    private readonly TextBox name;
    private readonly Note problem = new(ink: "InkAmber", above: 5, isQuiet: true), place = new(above: 5, isQuiet: true);
    private readonly bool tells;
    private readonly string first;
    private string id;

    /// <summary>Now is the group that a server is in, or null for none. Tells: below it is said where a new server goes.</summary>
    public GroupField(string? now, bool tells = false)
    {
        this.tells = tells;
        first = id = now is not null && main.Model.Grouped.Any(g => g.Name == now) ? now : "";
        list = Fields.List(GroupChoice.For(main.Model.Servers), id, Choose, "Group");
        list.HorizontalAlignment = HorizontalAlignment.Stretch;
        name = Fields.Text("", _ => Tell(), "Name of the new group", "Name, such as Shop");
        name.Visibility = Visibility.Collapsed;
        Grid.SetColumn(name, 1);
        IsTabStop = false;
        Content = new StackPanel { Children = { new Grid { ColumnSpacing = 12, ColumnDefinitions = { new(), new() }, Children = { list, name } }, problem, place } };
        Say();
    }

    public event Action? Changed;

    /// <summary>The name of the group; null for none.</summary>
    public string? Group => id switch { "" => null, GroupChoice.New => name.Text.Trim(), _ => id };
    public bool HasChanged => id != first;
    /// <summary>A new group needs a name that no other has.</summary>
    public bool Fits => id != GroupChoice.New || name.Text.Trim().Length > 0 && Wrong is null;
    private string? Wrong => id == GroupChoice.New ? GroupTag.Problem(name.Text, main.Model.Groups) : null;

    private void Choose(string now)
    {
        id = now;
        name.Visibility = id == GroupChoice.New ? Visibility.Visible : Visibility.Collapsed;
        if (id == GroupChoice.New) DispatcherQueue.TryEnqueue(() => name.Focus(FocusState.Programmatic));
        Tell();
    }

    private void Tell()
    {
        Say();
        Changed?.Invoke();
    }

    private void Say()
    {
        problem.Text = Wrong ?? "";
        place.Text = !tells || Wrong is not null ? "" : GroupTag.Place(Group, id == GroupChoice.New ? null : main.Model.Servers.Count(s => s.Group == id));
    }

    /// <summary>For the test and the pictures: chooses as a person does.</summary>
    internal void Pretend(string group, string called = "")
    {
        list.SelectedItem = list.Items.OfType<ComboBoxItem>().FirstOrDefault(i => (string)i.Tag == group);
        name.Text = called;
    }
    /// <summary>For the test: what it says about where a server goes, and what there is to choose.</summary>
    internal string Said => place.Text;
    internal IEnumerable<string> Choices => list.Items.OfType<ComboBoxItem>().Select(i => (string)i.Content);
}

/// <summary>With what Fleet signs in this once: a key, or a password that is not kept.</summary>
internal sealed partial class SignInWith : UserControl
{
    private readonly SelectorBar way;
    private readonly KeyField key;
    private readonly PasswordBox password = new() { PlaceholderText = "Used once, and not stored", Visibility = Visibility.Collapsed, VerticalAlignment = VerticalAlignment.Center };
    private bool usesKey = true;

    /// <summary>Hint is what counts without a key file.</summary>
    public SignInWith(string file, string hint)
    {
        key = new(file, "Key file", hint, () => Changed?.Invoke());
        way = Fields.Switch([new() { Id = "key", Title = "SSH key" }, new() { Id = "password", Title = "Password" }], "key", Choose, "Sign in with");
        AutomationProperties.SetName(password, "Password");
        password.PasswordChanged += (_, _) => Changed?.Invoke();
        foreach (var field in new FrameworkElement[] { key, password }) Grid.SetColumn(field, 1);
        IsTabStop = false;
        Content = new Grid { ColumnSpacing = 12, ColumnDefinitions = { new() { Width = GridLength.Auto }, new() }, Children = { way, key, password } };
        // Not longer than it is needed.
        Unloaded += (_, _) => Forget();
    }

    public event Action? Changed;
    /// <summary>The path of the key; null for the one Fleet uses by itself.</summary>
    public string? Key => usesKey && key.Text.Length > 0 ? key.Text : null;
    /// <summary>What is in the field of the key, also when it is empty; null when a password is used.</summary>
    public string? File => usesKey ? key.Text.Trim() : null;
    public string? Password => usesKey ? null : password.Password;
    public bool Fits => usesKey || password.Password.Length > 0;
    public void Forget() => password.Password = "";

    private void Choose(string id)
    {
        usesKey = id == "key";
        (key.Visibility, password.Visibility) = usesKey ? (Visibility.Visible, Visibility.Collapsed) : (Visibility.Collapsed, Visibility.Visible);
        Changed?.Invoke();
    }

    /// <summary>For the test: a password as somebody types it.</summary>
    internal void Pretend(string typed)
    {
        way.SelectedItem = way.Items[1];
        password.Password = typed;
    }
}

/// <summary>The path of a key file of this PC, typed or chosen.</summary>
internal sealed partial class KeyField : UserControl
{
    private readonly TextBox box;

    public KeyField(string now, string name, string hint, Action changed)
    {
        box = Fields.Text(now, _ => changed(), name, hint, isCode: true);
        box.VerticalAlignment = VerticalAlignment.Center;
        var browse = Pane.Act("Browse", null, async () =>
        {
            var picker = new FileOpenPicker(MainWindow.Current.AppWindow.Id) { CommitButtonText = "Choose" };
            picker.FileTypeFilter.Add("*");
            if (await picker.PickSingleFileAsync() is { } file) box.Text = file.Path;
        });
        AutomationProperties.SetName(browse, $"Browse for the file, {name}");
        Grid.SetColumn(browse, 1);
        IsTabStop = false;
        Content = new Grid { ColumnSpacing = 6, ColumnDefinitions = { new(), new() { Width = GridLength.Auto } }, Children = { box, browse } };
    }

    public string Text => box.Text.Trim();
}

/// <summary>The agent on its way to a server, stage by stage, and why it went no further.</summary>
internal sealed partial class SetupSteps : StackPanel
{
    private static readonly (string, string)[] Stages = [("connect", "Signing in"), ("install", "Installing the agent"), ("start", "Starting the agent"), ("answer", "Waiting for its first answer")];
    private readonly InfoBar problem = new() { IsClosable = false, IsOpen = true, Severity = InfoBarSeverity.Error, Visibility = Visibility.Collapsed };
    private readonly StepList steps = new();
    private readonly ContentControl details = new() { IsTabStop = false, HorizontalContentAlignment = HorizontalAlignment.Stretch };

    public SetupSteps()
    {
        Spacing = 14;
        foreach (var part in new UIElement[] { problem, steps, details }) Children.Add(part);
    }

    public bool IsBusy { get; private set; }
    /// <summary>How far it came, what it says when it failed, and the technical side of that.</summary>
    public string Reached { get; private set; } = "";
    public string Problem => problem.Visibility == Visibility.Visible ? $"{problem.Title} {problem.Message}".Trim() : "";
    public string Said { get; private set; } = "";
    public string? Code { get; private set; }

    /// <summary>Shows how the work gets on. True when it was done, false when it failed or nobody looks any more.</summary>
    public async Task<bool> Follow(Func<Action<Step>, CancellationToken, Task> work, CancellationToken stop)
    {
        Begin();
        IsBusy = true;
        try
        {
            await work(step => { steps.Show(step.Stage, step.State); Reached = step.Stage; }, stop);
            return true;
        }
        catch (OperationCanceledException) { return false; /* closed; the daemon goes on */ }
        catch (Exception wrong)
        {
            if (wrong is not FleetError) Log.Write("set up", wrong);
            steps.Fail();
            var (hint, more) = ((wrong as FleetError)?.Hint, (wrong as FleetError)?.Details);
            (Said, Code) = (more ?? "", (wrong as FleetError)?.Code);
            (problem.Title, problem.Message, problem.Visibility) = (hint is null ? "" : wrong.Message, hint ?? wrong.Message, Visibility.Visible);
            if (more is not null) details.Content = ServerMenu.Details(more);
            return false;
        }
        finally { IsBusy = false; }
    }

    /// <summary>What went wrong is over: somebody changes something.</summary>
    public void Forget() => (problem.Visibility, details.Content, Reached, Said, Code) = (Visibility.Collapsed, null, "", "", null);

    private void Begin()
    {
        Forget();
        steps.Plan(Stages);
        steps.Show("connect", JobState.Running);
    }

    /// <summary>For the pictures: how it looks half way.</summary>
    internal void Pretend()
    {
        Begin();
        steps.Show("install", JobState.Running);
    }
}
